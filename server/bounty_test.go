package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func h1Stub(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/hackers/programs/example/structured_scopes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[
			{"attributes":{"asset_identifier":"*.example.com","asset_type":"WILDCARD","eligible_for_submission":true,"eligible_for_bounty":true}},
			{"attributes":{"asset_identifier":"internal.example.com","asset_type":"DOMAIN","eligible_for_submission":false,"eligible_for_bounty":false}},
			{"attributes":{"asset_identifier":"weird","asset_type":"OTHER","eligible_for_submission":true,"eligible_for_bounty":false}}
		]}`)
	})
	mux.HandleFunc("/v1/hackers/programs/example", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":{"attributes":{"name":"Example","handle":"example","policy":"Be nice.\nNo spam."}}}`)
	})
	mux.HandleFunc("/v1/hackers/programs/broken/structured_scopes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/v1/hackers/programs/broken", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	stub := httptest.NewServer(mux)
	t.Cleanup(stub.Close)
	old := hackerOneBaseURL
	hackerOneBaseURL = stub.URL + "/v1"
	t.Cleanup(func() { hackerOneBaseURL = old })
}

func bountyFixture(t *testing.T) (*Server, func(method, path, body string) (int, map[string]any), string) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	t.Cleanup(func() { m.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	t.Cleanup(func() { stopTestServer(t, s, cancel) })
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) (int, map[string]any) {
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	return s, call, token
}

func TestHackerOneScopeAndBugsARKEX(t *testing.T) {
	s, call, _ := bountyFixture(t)
	h1Stub(t)

	code, out := call("POST", "/api/engagements/hackerone/preview", `{"handle":"example"}`)
	if code != 200 {
		t.Fatalf("preview status=%d out=%v", code, out)
	}
	if out["in_count"].(float64) != 1 || out["out_count"].(float64) != 1 || out["unsupported"].(float64) != 1 {
		t.Fatalf("preview counts=%v want 1/1/1", out)
	}
	if code, _ := call("POST", "/api/engagements/hackerone/preview", `{"handle":"broken"}`); code != 502 {
		t.Fatalf("broken preview status=%d want 502", code)
	}
	name := fmt.Sprintf("H1 eng %d", time.Now().UnixNano())
	if code, _ := call("POST", "/api/engagements", fmt.Sprintf(`{"name":%q,"hackerone_handle":"broken"}`, name)); code != 502 {
		t.Fatalf("create broken status=%d want 502", code)
	}
	code, out = call("POST", "/api/engagements", fmt.Sprintf(`{"name":%q,"hackerone_handle":"example"}`, name))
	if code != 201 {
		t.Fatalf("create status=%d out=%v", code, out)
	}
	eid := int64(out["id"].(float64))
	if out["hackerone_handle"] != "example" {
		t.Fatalf("created engagement missing handle: %v", out)
	}
	defer func() { _, _ = s.m.pg.DeleteEngagement(eid) }()

	code, out = call("GET", "/api/engagements", "")
	if code != 200 {
		t.Fatalf("list status=%d", code)
	}
	found := false
	for _, item := range out["engagements"].([]any) {
		m := item.(map[string]any)
		if int64(m["id"].(float64)) == eid {
			found = true
			scope := m["scope"].(map[string]any)
			if len(scope["in_scope"].([]any)) != 1 || len(scope["out_scope"].([]any)) != 1 {
				t.Fatalf("list scope=%v", scope)
			}
			if !strings.Contains(m["rules"].(string), "Be nice") {
				t.Fatalf("list rules=%v", m["rules"])
			}
		}
	}
	if !found {
		t.Fatal("created engagement missing from list")
	}

	code, out = call("POST", fmt.Sprintf("/api/engagements/%d/bugs", eid), `{"title":"XSS in login","asset":"https://app.example.com","severity":"high"}`)
	if code != 201 {
		t.Fatalf("create bug status=%d out=%v", code, out)
	}
	bid := int64(out["id"].(float64))
	code, out = call("GET", fmt.Sprintf("/api/engagements/%d/bugs?state=validating", eid), "")
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("list validating status=%d out=%v", code, out)
	}
	if code, _ := call("PATCH", fmt.Sprintf("/api/engagements/%d/bugs/%d", eid, bid), `{"state":"confirmed"}`); code != 200 {
		t.Fatalf("patch bug status=%d want 200", code)
	}
	code, out = call("GET", fmt.Sprintf("/api/engagements/%d/bugs?state=confirmed", eid), "")
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("list confirmed status=%d out=%v", code, out)
	}
	if code, _ := call("PATCH", fmt.Sprintf("/api/engagements/%d/bugs/%d", eid, bid), `{"state":"bogus"}`); code != 400 {
		t.Fatalf("bogus state status=%d want 400", code)
	}

	task, err := s.m.pg.CreateTaskWithOptions("finding task", "goal", db.TaskCreateOptions{EngagementID: &eid})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.m.pg.DeleteTask(task.ID) }()
	fid, err := s.m.pg.AddFinding(task.ID, 0, "xss", "XSS", "high", "summary", "evidence", "tester", nil)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := call("PATCH", fmt.Sprintf("/api/engagements/%d/bugs/%d", eid, bid), fmt.Sprintf(`{"finding_id":%d}`, fid)); code != 200 {
		t.Fatalf("link finding status=%d want 200", code)
	}
	if code, _ := call("PATCH", fmt.Sprintf("/api/engagements/%d/bugs/%d", eid, bid), `{"finding_id":null}`); code != 200 {
		t.Fatalf("unlink finding status=%d want 200", code)
	}
	var linked *int64
	if err := s.m.pg.QueryRow(`SELECT finding_id FROM engagement_bugs WHERE id=$1`, bid).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != nil {
		t.Fatalf("finding_id=%v after unlink, want nil", *linked)
	}
}

func TestBugTemplatesCRUDARKEX(t *testing.T) {
	s, call, token := bountyFixture(t)

	req := httptest.NewRequest("GET", "/api/bug-templates", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, starter := range []string{"Reflected XSS", "SQL Injection", "SSRF", "IDOR / Broken Access Control", "Authentication Bypass"} {
		if !strings.Contains(body, starter) {
			t.Fatalf("starter template %q missing: %s", starter, body)
		}
	}
	var out map[string]any
	_ = out
	code, out := call("POST", "/api/bug-templates", `{"name":"My XSS","title":"XSS {where}","severity":"high","state":"validating","details":"steps"}`)
	if code != 201 {
		t.Fatalf("create status=%d out=%v", code, out)
	}
	tid := int64(out["id"].(float64))
	if code, _ := call("POST", "/api/bug-templates", `{"name":"My XSS","title":"dup"}`); code != 409 {
		t.Fatalf("duplicate status=%d want 409", code)
	}
	code, out = call("PATCH", fmt.Sprintf("/api/bug-templates/%d", tid), `{"title":"Patched title","severity":"critical"}`)
	if code != 200 || out["title"] != "Patched title" {
		t.Fatalf("patch status=%d out=%v", code, out)
	}
	if code, _ := call("PATCH", fmt.Sprintf("/api/bug-templates/%d", tid), `{"severity":"bogus"}`); code != 400 {
		t.Fatalf("bogus severity status=%d want 400", code)
	}
	if code, _ := call("DELETE", fmt.Sprintf("/api/bug-templates/%d", tid), ""); code != 200 {
		t.Fatalf("delete status=%d want 200", code)
	}
	if code, _ := call("DELETE", fmt.Sprintf("/api/bug-templates/%d", tid), ""); code != 404 {
		t.Fatalf("re-delete status=%d want 404", code)
	}
}
