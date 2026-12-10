package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/llmpool"
)

func TestHealthReportsProviderDegradation(t *testing.T) {
	providerDegradeMu.Lock()
	providerDegradeEvents = nil
	providerDegradeMu.Unlock()

	key := []byte("0123456789abcdef0123456789abcdef")
	reg := llmpool.NewRegistry(nil, nil)
	reg.Trip(9, "no credits", true)
	s := &Server{jwtKey: key, llmHealth: reg}

	w := httptest.NewRecorder()
	s.health(w, httptest.NewRequest("GET", "/api/health", nil))
	if got := strings.TrimSpace(w.Body.String()); got != `{"ok":true}` {
		t.Fatalf("no token: %s", got)
	}

	recordProviderDegradeEvent(9, "breaker")
	tok, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/health", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	w = httptest.NewRecorder()
	s.health(w, r)

	var body struct {
		OK             bool                   `json:"ok"`
		Degraded       bool                   `json:"degraded"`
		ProviderEvents []providerDegradeEvent `json:"provider_events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if !body.OK || !body.Degraded {
		t.Fatalf("body=%s, want ok+degraded", w.Body.String())
	}
	if len(body.ProviderEvents) != 1 || body.ProviderEvents[0].ProfileID != 9 || body.ProviderEvents[0].Kind != "breaker" {
		t.Fatalf("events=%+v", body.ProviderEvents)
	}
	if _, err := time.Parse(time.RFC3339, body.ProviderEvents[0].Timestamp); err != nil {
		t.Fatalf("timestamp: %v", err)
	}
}

func TestProviderDegradeEventCap(t *testing.T) {
	providerDegradeMu.Lock()
	providerDegradeEvents = nil
	providerDegradeMu.Unlock()

	for i := int64(1); i <= 25; i++ {
		recordProviderDegradeEvent(i, "breaker")
	}
	got := recentProviderDegradeEvents()
	if len(got) != providerDegradeEventCap {
		t.Fatalf("len=%d, want %d", len(got), providerDegradeEventCap)
	}
	if got[0].ProfileID != 6 || got[len(got)-1].ProfileID != 25 {
		t.Fatalf("ring window=%+v", got)
	}
}
