package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// Один журнал на проект и клиента. Содержимое заметок не попадает
// в имена файлов и сообщения об ошибках.
type developmentState struct {
	Route, Path, Client, Assigned string
	// Cursor — позиция перед первым ещё не завершённым событием.
	Cursor  uint64
	Pending []pendingNote
}
type pendingNote struct {
	ID, Source, Text     string
	Expires              int64
	Processed, LocalOnly bool
}

type developmentJournal struct {
	mu      sync.Mutex
	key     cipher.AEAD
	streams sync.Map
}

func (j *developmentJournal) lock(name string) func() {
	v, _ := j.streams.LoadOrStore(name, new(sync.Mutex))
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func developmentFile(home, path, client string) string {
	return filepath.Join(home, "development", fmt.Sprintf("%x.queue", sha256.Sum256([]byte(path+"\x00"+client))))
}

func (j *developmentJournal) seal(dir string) (cipher.AEAD, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.key != nil {
		return j.key, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, "queue.key")
	key, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		files, err := filepath.Glob(filepath.Join(dir, "*.queue"))
		if err != nil || len(files) != 0 {
			return nil, errors.New("нет ключа очереди разработки")
		}
		key = make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(key)
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("повреждён ключ очереди разработки")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	j.key, err = cipher.NewGCMWithRandomNonce(block)
	return j.key, err
}

const maxJournal = 4 << 20

func (j *developmentJournal) read(name string) (developmentState, error) {
	var s developmentState
	f, err := os.Open(name)
	if err != nil {
		return s, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxJournal+1))
	if err != nil || len(b) > maxJournal {
		return s, errors.New("не удалось прочитать очередь разработки")
	}
	a, err := j.seal(filepath.Dir(name))
	if err != nil {
		return s, err
	}
	raw, err := a.Open(nil, nil, b, []byte(filepath.Base(name)))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(raw, &s)
	return s, err
}

func (j *developmentJournal) save(name string, s *developmentState) error {
	dir := filepath.Dir(name)
	a, err := j.seal(dir)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(raw)+a.Overhead() > maxJournal || len(s.Pending) > 256 {
		return errors.New("очередь разработки заполнена")
	}
	data := a.Seal(nil, nil, raw, []byte(filepath.Base(name)))
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), name)
}
