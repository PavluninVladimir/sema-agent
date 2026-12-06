# Сборка жителя машины (semaagent). Бинарник кросс-компилируется, а не
# собирается на месте: обновление на Linux — замена файла и перезапуск
# службы, ни Go, ни исходники там не нужны (design.md, решение 4).

BIN := semaagent
# номер «главная.младшая.выпуск» (version.sh); выпуск в CI передаёт его сам
VERSION ?= $(shell ./version.sh 2>/dev/null || echo dev)
LDFLAGS := -X main.Version=$(VERSION)

.PHONY: build linux linux-amd64 linux-arm64 mac mac-amd64 mac-arm64 dist fmt vet test clean

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/semaagent

# обе архитектуры разом — Pi под ARM, VPS обычно amd64
linux: linux-amd64 linux-arm64

linux-amd64:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-amd64 ./cmd/semaagent

linux-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o dist/$(BIN)-linux-arm64 ./cmd/semaagent

mac:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o dist/$(BIN)-darwin-$(shell go env GOARCH) ./cmd/semaagent

mac-amd64:
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o dist/$(BIN)-darwin-amd64 ./cmd/semaagent

mac-arm64:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o dist/$(BIN)-darwin-arm64 ./cmd/semaagent

# выпуск: четыре бинарника и суммы — то, что агент качает при обновлении
dist: linux-amd64 linux-arm64 mac-amd64 mac-arm64
	cd dist && shasum -a 256 $(BIN)-linux-amd64 $(BIN)-linux-arm64 $(BIN)-darwin-amd64 $(BIN)-darwin-arm64 > SHA256SUMS

fmt:
	gofmt -l .

vet:
	go vet ./...

test:
	go test ./...

clean:
	rm -rf dist $(BIN)
