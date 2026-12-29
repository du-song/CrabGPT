package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrivateQR(t *testing.T) {
	b := bridge{state: state{"scan", "private-qr"}, token: "secret"}
	for _, c := range []struct {
		host, auth string
		allowed    bool
	}{{address, "", false}, {address, "Bearer wrong", false}, {"other.local", "Bearer secret", false}, {address, "Bearer secret", true}} {
		req := httptest.NewRequest("POST", "http://"+c.host+"/status", nil)
		req.Header.Set("Authorization", c.auth)
		w := httptest.NewRecorder()
		b.serve(context.Background(), w, req)
		if strings.Contains(w.Body.String(), "private-qr") != c.allowed || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("QR access control failed")
		}
	}
}
