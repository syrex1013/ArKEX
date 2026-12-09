package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// EngagementScopeEntry is one identifier from a HackerOne structured scope.
type EngagementScopeEntry struct {
	Identifier string `json:"identifier"`
	AssetType  string `json:"asset_type"`
	Bounty     bool   `json:"bounty"`
}

// EngagementScope is the JSONB stored on engagements.scope when loaded from
// HackerOne. Empty scope ('{}') means unset: no enforcement.
type EngagementScope struct {
	Source      string                 `json:"source"`
	Handle      string                 `json:"handle"`
	FetchedAt   string                 `json:"fetched_at"`
	InScope     []EngagementScopeEntry `json:"in_scope"`
	OutScope    []EngagementScopeEntry `json:"out_scope"`
	Unsupported int                    `json:"unsupported"`
}

// EngagementScopeFor resolves the engagement scope for a task or conversation.
func (d *DB) EngagementScopeFor(ref TargetScopeRef) (EngagementScope, bool, error) {
	if err := ref.check(); err != nil {
		return EngagementScope{}, false, err
	}
	var raw []byte
	var err error
	if ref.TaskID > 0 {
		err = d.QueryRow(`SELECT e.scope FROM engagements e JOIN tasks t ON t.engagement_id=e.id WHERE t.id=$1`, ref.TaskID).Scan(&raw)
	} else {
		err = d.QueryRow(`SELECT e.scope FROM engagements e JOIN conversations c ON c.engagement_id=e.id WHERE c.id=$1`, ref.ConversationID).Scan(&raw)
	}
	if err == sql.ErrNoRows {
		return EngagementScope{}, false, nil
	}
	if err != nil {
		return EngagementScope{}, false, err
	}
	if len(raw) == 0 || string(raw) == "{}" || string(raw) == "null" {
		return EngagementScope{}, false, nil
	}
	var sc EngagementScope
	if err := json.Unmarshal(raw, &sc); err != nil {
		return EngagementScope{}, false, fmt.Errorf("parse engagement scope: %w", err)
	}
	if len(sc.InScope) == 0 && len(sc.OutScope) == 0 {
		return EngagementScope{}, false, nil
	}
	return sc, true, nil
}

// EngagementScopeForExploration returns scope+rules for the task owning the exploration.
func (s *ExplorationStore) EngagementScopeForExploration() (EngagementScope, string, bool) {
	if s == nil || s.db == nil {
		return EngagementScope{}, "", false
	}
	var raw []byte
	var rules string
	err := s.db.QueryRow(`SELECT e.scope, e.rules FROM engagements e JOIN tasks t ON t.engagement_id=e.id WHERE t.exploration_id=$1 LIMIT 1`, s.expID).Scan(&raw, &rules)
	if err != nil || len(raw) == 0 || string(raw) == "{}" {
		return EngagementScope{}, "", false
	}
	var sc EngagementScope
	if json.Unmarshal(raw, &sc) != nil || (len(sc.InScope) == 0 && len(sc.OutScope) == 0) {
		return EngagementScope{}, "", false
	}
	return sc, rules, true
}

// HasEngagementScope reports whether the ref's engagement has a scope set.
func (d *DB) HasEngagementScope(ref TargetScopeRef) bool {
	_, found, err := d.EngagementScopeFor(ref)
	return err == nil && found
}

// HasEngagementScopeForTask is for callers holding an ExplorationStore.
func (s *ExplorationStore) HasEngagementScopeForTask(taskID int64) bool {
	if s == nil || s.db == nil {
		return false
	}
	return s.db.HasEngagementScope(TargetScopeRef{TaskID: taskID})
}

func scopeEntryHost(e EngagementScopeEntry) string {
	id := strings.TrimSpace(e.Identifier)
	if e.AssetType == "URL" {
		if u, err := url.Parse(id); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
		if parsed, err := url.Parse("//" + id); err == nil {
			return parsed.Hostname()
		}
		return ""
	}
	// Strip scheme/path/port-ish residue for domain-ish identifiers.
	if strings.Contains(id, "://") {
		if u, err := url.Parse(id); err == nil {
			id = u.Hostname()
		}
	}
	if h, _, err := net.SplitHostPort(id); err == nil {
		id = h
	}
	if i := strings.IndexByte(id, '/'); i >= 0 {
		id = id[:i]
	}
	return strings.TrimSuffix(strings.TrimSpace(id), ".")
}

// EntryMatchesScope reports whether entry covers any of domains or ips.
// WILDCARD is a true suffix match (not substring): *.example.com covers
// a.example.com but never a.example.com.evil.com or fakeexample.com.
func EntryMatchesScope(e EngagementScopeEntry, domains, ips []string) bool {
	switch e.AssetType {
	case "WILDCARD":
		base := strings.TrimPrefix(strings.ToLower(scopeEntryHost(e)), "*.")
		base = strings.TrimPrefix(base, ".")
		if base == "" {
			return false
		}
		for _, d := range domains {
			d = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
			if strings.HasSuffix(d, "."+base) {
				return true
			}
		}
		return false
	case "DOMAIN", "URL":
		host := strings.ToLower(scopeEntryHost(e))
		if host == "" {
			return false
		}
		host = strings.TrimPrefix(host, "*.")
		for _, d := range domains {
			if strings.EqualFold(strings.TrimSpace(d), host) {
				return true
			}
		}
		// A literal IP candidate also counts as the host form.
		for _, ip := range ips {
			if ip == host {
				return true
			}
		}
		return false
	case "IP":
		want := strings.TrimSpace(e.Identifier)
		for _, ip := range ips {
			cand := strings.TrimSpace(ip)
			if cand == want {
				return true
			}
			if p, err := netip.ParsePrefix(cand); err == nil && p.Addr().String() == want {
				return true
			}
		}
		return false
	case "CIDR":
		_, ipnet, err := net.ParseCIDR(strings.TrimSpace(e.Identifier))
		if err != nil {
			return false
		}
		for _, ip := range ips {
			cand := strings.TrimSpace(ip)
			if pip := net.ParseIP(cand); pip != nil && ipnet.Contains(pip) {
				return true
			}
			if p, err := netip.ParsePrefix(cand); err == nil {
				ones, _ := ipnet.Mask.Size()
				if ipnet.Contains(net.ParseIP(p.Addr().String())) && p.Bits() >= ones {
					return true
				}
			}
		}
		return false
	}
	return false
}

func scopeEntriesMatch(entries []EngagementScopeEntry, domains, ips []string) (EngagementScopeEntry, bool) {
	for _, e := range entries {
		if EntryMatchesScope(e, domains, ips) {
			return e, true
		}
	}
	return EngagementScopeEntry{}, false
}

// OutMatch returns the out-of-scope entry covering domains/ips, if any.
func (s EngagementScope) OutMatch(domains, ips []string) (EngagementScopeEntry, bool) {
	return scopeEntriesMatch(s.OutScope, domains, ips)
}

// InMatch returns the in-scope entry covering domains/ips, if any.
func (s EngagementScope) InMatch(domains, ips []string) (EngagementScopeEntry, bool) {
	return scopeEntriesMatch(s.InScope, domains, ips)
}

// HasIPEntries reports whether any in-scope entry matches by address.
func (s EngagementScope) HasIPEntries() bool {
	for _, e := range s.InScope {
		if e.AssetType == "IP" || e.AssetType == "CIDR" {
			return true
		}
	}
	return false
}
