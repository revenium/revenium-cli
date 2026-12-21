package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// catalogRequest is one request the catalogue stub received.
type catalogRequest struct {
	method, path, rawQuery string
}

// catalogStub is an adversarial stand-in for the model catalogue collection.
// It filters only on the keys the server honours (query, exactMatch,
// provider), ignores every other key, and fails the test if the retired
// path-segment name endpoint is ever called. A command that misspells a key or
// forgets one gets the whole catalogue back, so its test goes red.
type catalogStub struct {
	t *testing.T

	mu sync.Mutex
	// rows is the catalogue in server order.
	rows []map[string]interface{}
	// listStatus, when non-zero, is answered with a stub failure body.
	listStatus int
	// onePerPage forces one row per page, whatever size was asked for.
	onePerPage bool
	// ignoreExactMatch makes the stub treat exactMatch=true as a substring
	// search, the way a server that dropped the switch would.
	ignoreExactMatch bool
	recorded         []catalogRequest
}

// catalogRow builds one fixture row with a null team.
func catalogRow(id, name, provider string) map[string]interface{} {
	return map[string]interface{}{
		"id":       id,
		"name":     name,
		"provider": provider,
		"mode":     "CHAT",
		"created":  "2024-06-01T12:00:00Z",
		"team":     nil,
	}
}

// catalogFixture returns the stub's default rows. The names are chosen to
// break a naive implementation: case variants of one name, a name that is a
// prefix of another, a team clone sharing a global row's name, names holding
// `/`, `@` and `:`, and one provider stored in lower case among upper-case
// spellings.
func catalogFixture() []map[string]interface{} {
	clone := catalogRow("mdl-c2", "anthropic/claude-3-haiku", "OPENROUTER")
	clone["team"] = map[string]interface{}{"id": "tm-1", "resourceType": "organization", "label": "Acme Team"}
	clone["teamId"] = "tm-1"

	return []map[string]interface{}{
		catalogRow("mdl-g1", "gpt-4o-mini", "OPENAI"),
		catalogRow("mdl-g2", "GPT-4o-mini", "AZURE_OPENAI"),
		catalogRow("mdl-o1", "openai/gpt-4o-mini", "OPENROUTER"),
		catalogRow("mdl-o2", "openai/gpt-4o-mini-2024-07-18", "OPENROUTER"),
		catalogRow("mdl-c1", "anthropic/claude-3-haiku", "OPENROUTER"),
		clone,
		catalogRow("mdl-t1", "typesafe/jev-1.14.0", "openrouter"),
		catalogRow("mdl-x1", "x-ai/grok-2", "OPENROUTER"),
		catalogRow("mdl-a1", "claude-3-5-sonnet@20240620", "ANTHROPIC"),
		catalogRow("mdl-m1", "meta/llama:free", "OPENROUTER"),
	}
}

// newCatalogStub starts the catalogue stub with the default fixture rows. The
// server is closed when the test ends.
func newCatalogStub(t *testing.T) (*catalogStub, *httptest.Server) {
	t.Helper()
	s := &catalogStub{t: t, rows: catalogFixture()}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, srv
}

// requests returns a copy of every request the stub has received.
func (s *catalogStub) requests() []catalogRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]catalogRequest, len(s.recorded))
	copy(out, s.recorded)
	return out
}

// catalogQuery returns the request's query with the keys the client adds on
// its own (teamId, tenantId, page, size) removed, leaving only what the
// command chose to send.
func catalogQuery(u *url.URL) url.Values {
	q := u.Query()
	for _, k := range []string{"teamId", "tenantId", "page", "size"} {
		q.Del(k)
	}
	return q
}

func (s *catalogStub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.recorded = append(s.recorded, catalogRequest{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery})
	rows := make([]map[string]interface{}, len(s.rows))
	copy(rows, s.rows)
	listStatus, onePerPage, ignoreExactMatch := s.listStatus, s.onePerPage, s.ignoreExactMatch
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")

	if strings.Contains(r.URL.Path, "/models/name/") {
		s.t.Errorf("the path-segment endpoint must never be called: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.URL.Path != "/v2/api/sources/ai/models" {
		s.t.Errorf("unexpected request to the catalogue stub: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if listStatus != 0 {
		w.WriteHeader(listStatus)
		_, _ = w.Write([]byte(`{"message":"stub failure"}`))
		return
	}

	q := r.URL.Query()
	matched := rows[:0:0]
	for _, row := range rows {
		name, _ := row["name"].(string)
		if values, ok := q["query"]; ok {
			want := values[0]
			if q.Get("exactMatch") == "true" && !ignoreExactMatch {
				if !strings.EqualFold(name, want) {
					continue
				}
			} else if !strings.Contains(strings.ToLower(name), strings.ToLower(want)) {
				continue
			}
		}
		if values, ok := q["provider"]; ok {
			if p, _ := row["provider"].(string); p != values[0] {
				continue
			}
		}
		matched = append(matched, row)
	}

	size := 20
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 {
		size = v
	}
	if onePerPage {
		size = 1
	}
	number := 0
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v >= 0 {
		number = v
	}

	total := len(matched)
	if total == 0 {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"page": map[string]interface{}{"size": size, "totalElements": 0, "totalPages": 0, "number": number},
		})
		return
	}
	totalPages := (total + size - 1) / size
	start := number * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"_embedded": map[string]interface{}{"aIModelResourceList": matched[start:end]},
		"page":      map[string]interface{}{"size": size, "totalElements": total, "totalPages": totalPages, "number": number},
	})
}
