package gemini

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEmbedderQueryAndBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if _, isBatch := req["requests"]; isBatch {
			_, _ = w.Write([]byte(`{"embeddings":[{"values":[0.1,0.2,0.3]},{"values":[0.4,0.5,0.6]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"embedding":{"values":[0.7,0.8,0.9]}}`))
	}))
	defer srv.Close()

	// Verify helper postJSON against mock server directly
	emb := NewEmbedder("test-key")
	body, err := emb.postJSON(context.Background(), srv.URL+"/embed", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("postJSON single gagal: %v", err)
	}
	var one struct {
		Embedding struct {
			Values []float32 `json:"values"`
		} `json:"embedding"`
	}
	if err := json.Unmarshal(body, &one); err != nil || len(one.Embedding.Values) != 3 {
		t.Fatalf("decode single embedding gagal: err=%v len=%d", err, len(one.Embedding.Values))
	}

	batchBody, err := emb.postJSON(context.Background(), srv.URL+"/batch", map[string]any{"requests": []any{1, 2}})
	if err != nil {
		t.Fatalf("postJSON batch gagal: %v", err)
	}
	var many struct {
		Embeddings []struct {
			Values []float32 `json:"values"`
		} `json:"embeddings"`
	}
	if err := json.Unmarshal(batchBody, &many); err != nil || len(many.Embeddings) != 2 {
		t.Fatalf("decode batch embedding gagal: err=%v len=%d", err, len(many.Embeddings))
	}
}
