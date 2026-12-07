package gemini

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatFallbackOn503(t *testing.T) {
	calls := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		if strings.Contains(r.URL.Path, "model-a") {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":503,"status":"UNAVAILABLE"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"Berhasil dari fallback"}]}}]}`))
	}))
	defer srv.Close()

	client := NewChatClient("k", []string{"model-a", "model-b"}, nil)
	client.endpointFmt = srv.URL + "/%s?key=%s"

	reply, err := client.Ask(context.Background(), "halo")
	if err != nil {
		t.Fatalf("Ask gagal padahal fallback model-b sehat: %v", err)
	}
	if reply != "Berhasil dari fallback" {
		t.Fatalf("reply = %q, ingin 'Berhasil dari fallback'", reply)
	}
	if len(calls) != 3 { // 2 retries on model-a + 1 success on model-b
		t.Fatalf("jumlah HTTP calls = %d (%v), ingin 3", len(calls), calls)
	}
}

func TestChatAll503ReturnsErrUpstreamBusy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":503,"status":"UNAVAILABLE"}}`))
	}))
	defer srv.Close()

	client := NewChatClient("k", []string{"model-a", "model-b"}, nil)
	client.endpointFmt = srv.URL + "/%s?key=%s"

	_, err := client.Ask(context.Background(), "halo")
	if !errors.Is(err, ErrUpstreamBusy) {
		t.Fatalf("error = %v, ingin errors.Is(err, ErrUpstreamBusy)", err)
	}
}
