package main

import (
	"strings"
	"testing"
)

func TestPairRejectNetwork(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8766", "host:1234", "127.0.0.1:0", "192.168.0.1:8888"} {
		err := pairDesktop(t.TempDir(), strings.NewReader(`{"socket":"/tmp/sema.sock","code":"example","link":"`+addr+`"}`))
		if err == nil || !strings.Contains(err.Error(), "локальный адрес") {
			t.Fatal(addr, err)
		}
	}
}
