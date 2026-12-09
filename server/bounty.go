package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

// hackerOneBaseURL is a var so tests can point the client at an httptest stub.
var hackerOneBaseURL = "https://api.hackerone.com/v1"

var errH1NotPublic = errors.New("hackerone program not publicly accessible")

var h1HandleRE = regexp.MustCompile(`^[a-z0-9_-]+$`)

func normalizeH1Handle(s string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(s))
	if h == "" || len(h) > 100 || !h1HandleRE.MatchString(h) {
		return "", false
	}
	return h, true
}

type h1ScopeAttributes struct {
	AssetIdentifier    string `json:"asset_identifier"`
	IdentifierAlt      string `json:"identifier"`
	AssetType          string `json:"asset_type"`
	EligibleSubmission bool   `json:"eligible_for_submission"`
	EligibleBounty     bool   `json:"eligible_for_bounty"`
}

type h1ScopePage struct {
	Data []struct {
		Attributes h1ScopeAttributes `json:"attributes"`
	} `json:"data"`
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

type h1Program struct {
	Data struct {
		Attributes struct {
			Policy string `json:"policy"`
			Name   string `json:"name"`
			Handle string `json:"handle"`
		} `json:"attributes"`
	} `json:"data"`
}

var h1SupportedTypes = map[string]bool{"URL": true, "WILDCARD": true, "DOMAIN": true, "CIDR": true, "IP": true}

func h1Get(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		return errH1NotPublic
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hackerone request failed: %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// fetchHackerOne loads scope + policy for a public program, anonymously.
func fetchHackerOne(ctx context.Context, handle string) (db.EngagementScope, string, error) {
	base := strings.TrimSuffix(hackerOneBaseURL, "/")
	sc := db.EngagementScope{
		Source: "hackerone", Handle: handle, FetchedAt: time.Now().UTC().Format(time.RFC3339),
		InScope: []db.EngagementScopeEntry{}, OutScope: []db.EngagementScopeEntry{},
	}
	next := fmt.Sprintf("%s/hackers/programs/%s/structured_scopes?page[size]=100&page[number]=1", base, url.PathEscape(handle))
	for page := 1; page <= 10; page++ {
		var p h1ScopePage
		if err := h1Get(ctx, next, &p); err != nil {
			return db.EngagementScope{}, "", err
		}
		for _, item := range p.Data {
			a := item.Attributes
			id := a.AssetIdentifier
			if id == "" {
				id = a.IdentifierAlt
			}
			typ := strings.ToUpper(strings.TrimSpace(a.AssetType))
			if id == "" || !h1SupportedTypes[typ] {
				sc.Unsupported++
				continue
			}
			entry := db.EngagementScopeEntry{Identifier: id, AssetType: typ, Bounty: a.EligibleBounty}
			if a.EligibleSubmission {
				sc.InScope = append(sc.InScope, entry)
			} else {
				sc.OutScope = append(sc.OutScope, entry)
			}
		}
		if p.Links.Next != "" {
			if page == 10 {
				return db.EngagementScope{}, "", errors.New("hackerone scope exceeds 10 pages")
			}
			next = p.Links.Next
			continue
		}
		if len(p.Data) < 100 {
			break
		}
		if page == 10 {
			return db.EngagementScope{}, "", errors.New("hackerone scope exceeds 10 pages")
		}
		next = fmt.Sprintf("%s/hackers/programs/%s/structured_scopes?page[size]=100&page[number]=%d", base, url.PathEscape(handle), page+1)
	}
	var prog h1Program
	if err := h1Get(ctx, fmt.Sprintf("%s/hackers/programs/%s", base, url.PathEscape(handle)), &prog); err != nil {
		return db.EngagementScope{}, "", err
	}
	return sc, prog.Data.Attributes.Policy, nil
}

func writeH1FetchErr(w http.ResponseWriter, handle string, err error) {
	if errors.Is(err, errH1NotPublic) {
		writeErr(w, 502, fmt.Sprintf("HackerOne program %q is not publicly accessible or does not exist", handle))
		return
	}
	writeErr(w, 502, "Failed to load HackerOne program")
}

func (s *Server) hackerOnePreview(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Handle string `json:"handle"`
	}
	if decode(w, r, &q) != nil {
		writeErr(w, 400, "Invalid HackerOne program handle")
		return
	}
	handle, ok := normalizeH1Handle(q.Handle)
	if !ok {
		writeErr(w, 400, "Invalid HackerOne program handle")
		return
	}
	sc, policy, err := fetchHackerOne(r.Context(), handle)
	if err != nil {
		writeH1FetchErr(w, handle, err)
		return
	}
	preview := policy
	if len(preview) > 500 {
		preview = preview[:500]
	}
	writeJSON(w, 200, map[string]any{
		"scope": sc, "rules_preview": preview,
		"in_count": len(sc.InScope), "out_count": len(sc.OutScope), "unsupported": sc.Unsupported,
	})
}

func (s *Server) hackerOneLoad(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad engagement id")
		return
	}
	var q struct {
		Handle string `json:"handle"`
	}
	if decode(w, r, &q) != nil {
		writeErr(w, 400, "Invalid HackerOne program handle")
		return
	}
	handle := strings.TrimSpace(q.Handle)
	if handle == "" {
		if err := pg.SetEngagementHackerOne(id, "", "{}", ""); err != nil {
			writeEngagementError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	handle, ok2 := normalizeH1Handle(handle)
	if !ok2 {
		writeErr(w, 400, "Invalid HackerOne program handle")
		return
	}
	sc, policy, err := fetchHackerOne(r.Context(), handle)
	if err != nil {
		writeH1FetchErr(w, handle, err)
		return
	}
	raw, _ := json.Marshal(sc)
	if err := pg.SetEngagementHackerOne(id, handle, string(raw), policy); err != nil {
		writeEngagementError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

var bugStates = map[string]bool{"confirmed": true, "validating": true, "not_confirmed": true, "false_positive": true}

type bugInput struct {
	Title             *string         `json:"title"`
	Asset             *string         `json:"asset"`
	Severity          *string         `json:"severity"`
	State             *string         `json:"state"`
	Details           *string         `json:"details"`
	HackerOneReportID *string         `json:"hackerone_report_id"`
	Bounty            *string         `json:"bounty"`
	FindingID         json.RawMessage `json:"finding_id"`
}

// findingRef parses finding_id: present=false when omitted, id=0 when null.
func (b bugInput) findingRef() (present bool, id int64) {
	if len(b.FindingID) == 0 {
		return false, 0
	}
	if string(b.FindingID) == "null" {
		return true, 0
	}
	var v int64
	if json.Unmarshal(b.FindingID, &v) != nil {
		return true, 0
	}
	return true, v
}

func strVal(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

func bugPage(r *http.Request) (limit, offset int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	if page > 1000000 {
		page = 1000000
	}
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	return limit, (page - 1) * limit
}

func engagementExists(w http.ResponseWriter, r *http.Request, pg *db.DB, id int64) bool {
	var ok bool
	if err := pg.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM engagements WHERE id=$1)`, id).Scan(&ok); err != nil {
		writeErr(w, 503, err.Error())
		return false
	}
	if !ok {
		writeErr(w, 404, "engagement not found")
		return false
	}
	return true
}

func (s *Server) listBugs(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad engagement id")
		return
	}
	if !engagementExists(w, r, pg, id) {
		return
	}
	limit, offset := bugPage(r)
	q := r.URL.Query()
	state := q.Get("state")
	if !bugStates[state] {
		state = ""
	}
	const where = `engagement_id=$1 AND ($4='' OR title ILIKE $4 OR asset ILIKE $4 OR details ILIKE $4) AND ($5='' OR state=$5)`
	var raw json.RawMessage
	err := pg.QueryRowContext(r.Context(), `SELECT jsonb_build_object('total',(SELECT count(*) FROM engagement_bugs WHERE `+where+`),'items',COALESCE(jsonb_agg(x),'[]')) FROM (SELECT id,engagement_id,finding_id,title,asset,severity,state,details,hackerone_report_id,bounty,created_at,updated_at FROM engagement_bugs WHERE `+where+` ORDER BY id DESC LIMIT $2 OFFSET $3) x`, id, limit, offset, "%"+q.Get("q")+"%", state).Scan(&raw)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, raw)
}

func (s *Server) createBug(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad engagement id")
		return
	}
	if !engagementExists(w, r, pg, id) {
		return
	}
	var q bugInput
	if decode(w, r, &q) != nil {
		writeErr(w, 400, "Invalid bug")
		return
	}
	title := strings.TrimSpace(strVal(q.Title, ""))
	if title == "" {
		writeErr(w, 400, "Bug title required")
		return
	}
	severity := strVal(q.Severity, "low")
	if severity == "" {
		severity = "low"
	}
	if !db.ValidSeverity(severity) {
		writeErr(w, 400, "Invalid severity")
		return
	}
	state := strVal(q.State, "validating")
	if state == "" {
		state = "validating"
	}
	if !bugStates[state] {
		writeErr(w, 400, "Invalid bug state")
		return
	}
	var findingID any
	if _, fid := q.findingRef(); fid > 0 {
		findingID = fid
	}
	var newID int64
	err := pg.QueryRowContext(r.Context(), `INSERT INTO engagement_bugs(engagement_id,finding_id,title,asset,severity,state,details,hackerone_report_id,bounty) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		id, findingID, title, strVal(q.Asset, ""), severity, state, strVal(q.Details, ""), strVal(q.HackerOneReportID, ""), strVal(q.Bounty, "")).Scan(&newID)
	if err != nil {
		writeErr(w, 409, "Change rejected: invalid reference or conflicting state")
		return
	}
	writeJSON(w, 201, map[string]any{"id": newID})
}

func (s *Server) updateBug(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad engagement id")
		return
	}
	bid, ok := pathInt(r, "bid")
	if !ok || bid <= 0 {
		writeErr(w, 400, "bad bug id")
		return
	}
	var q bugInput
	if decode(w, r, &q) != nil {
		writeErr(w, 400, "Invalid bug")
		return
	}
	sets, args, n := []string{}, []any{}, 1
	add := func(col string, v any) {
		sets = append(sets, fmt.Sprintf("%s=$%d", col, n))
		args = append(args, v)
		n++
	}
	if q.Title != nil {
		if strings.TrimSpace(*q.Title) == "" {
			writeErr(w, 400, "Bug title required")
			return
		}
		add("title", *q.Title)
	}
	if q.Asset != nil {
		add("asset", *q.Asset)
	}
	if q.Severity != nil {
		if !db.ValidSeverity(*q.Severity) {
			writeErr(w, 400, "Invalid severity")
			return
		}
		add("severity", *q.Severity)
	}
	if q.State != nil {
		if !bugStates[*q.State] {
			writeErr(w, 400, "Invalid bug state")
			return
		}
		add("state", *q.State)
	}
	if q.Details != nil {
		add("details", *q.Details)
	}
	if q.HackerOneReportID != nil {
		add("hackerone_report_id", *q.HackerOneReportID)
	}
	if q.Bounty != nil {
		add("bounty", *q.Bounty)
	}
	if present, fid := q.findingRef(); present {
		if fid > 0 {
			add("finding_id", fid)
		} else {
			add("finding_id", nil)
		}
	}
	sets = append(sets, "updated_at=now()")
	query := fmt.Sprintf(`UPDATE engagement_bugs SET %s WHERE engagement_id=$%d AND id=$%d`, strings.Join(sets, ","), n, n+1)
	args = append(args, id, bid)
	res, err := pg.ExecContext(r.Context(), query, args...)
	if err != nil {
		writeErr(w, 409, "Change rejected: invalid reference or conflicting state")
		return
	}
	count, _ := res.RowsAffected()
	if count == 0 {
		writeErr(w, 404, "Not found")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// Bug templates: global reusable bug presets (like task templates).
type bugTemplateInput struct {
	Name              *string `json:"name"`
	Title             *string `json:"title"`
	Asset             *string `json:"asset"`
	Severity          *string `json:"severity"`
	State             *string `json:"state"`
	Details           *string `json:"details"`
	HackerOneReportID *string `json:"hackerone_report_id"`
	Bounty            *string `json:"bounty"`
}

const bugTemplateCols = `id,name,title,asset,severity,state,details,hackerone_report_id,bounty,seed,created_at,updated_at`

func (s *Server) listBugTemplates(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var raw json.RawMessage
	if err := pg.QueryRowContext(r.Context(), `SELECT COALESCE(jsonb_agg(x ORDER BY x.seed DESC, x.name),'[]') FROM (SELECT `+bugTemplateCols+` FROM bug_templates) x`).Scan(&raw); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, raw)
}

func validateBugTemplate(q bugTemplateInput, requireName bool) bool {
	if requireName && (q.Name == nil || strings.TrimSpace(*q.Name) == "") {
		return false
	}
	if q.Name != nil && len(strings.TrimSpace(*q.Name)) > 200 {
		return false
	}
	if q.Severity != nil && *q.Severity != "" && !db.ValidSeverity(*q.Severity) {
		return false
	}
	if q.State != nil && *q.State != "" && !bugStates[*q.State] {
		return false
	}
	return true
}

func (s *Server) createBugTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var q bugTemplateInput
	if decode(w, r, &q) != nil || !validateBugTemplate(q, true) {
		writeErr(w, 400, "Bug template name, severity, and state required and must be valid")
		return
	}
	severity := strVal(q.Severity, "low")
	if severity == "" {
		severity = "low"
	}
	state := strVal(q.State, "validating")
	if state == "" {
		state = "validating"
	}
	var raw json.RawMessage
	err := pg.QueryRowContext(r.Context(), `INSERT INTO bug_templates(name,title,asset,severity,state,details,hackerone_report_id,bounty) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING to_jsonb(bug_templates)`, strings.TrimSpace(*q.Name), strVal(q.Title, ""), strVal(q.Asset, ""), severity, state, strVal(q.Details, ""), strVal(q.HackerOneReportID, ""), strVal(q.Bounty, "")).Scan(&raw)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "unique") {
			writeErr(w, 409, "Bug template name already exists")
		} else {
			writeErr(w, 500, err.Error())
		}
		return
	}
	writeJSON(w, 201, raw)
}

func (s *Server) updateBugTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad bug template id")
		return
	}
	var q bugTemplateInput
	if decode(w, r, &q) != nil || !validateBugTemplate(q, false) {
		writeErr(w, 400, "Invalid bug template")
		return
	}
	sets, args, n := []string{}, []any{}, 1
	add := func(col string, v any) {
		sets = append(sets, fmt.Sprintf("%s=$%d", col, n))
		args = append(args, v)
		n++
	}
	if q.Name != nil {
		if strings.TrimSpace(*q.Name) == "" {
			writeErr(w, 400, "Bug template name required")
			return
		}
		add("name", strings.TrimSpace(*q.Name))
	}
	if q.Title != nil {
		add("title", *q.Title)
	}
	if q.Asset != nil {
		add("asset", *q.Asset)
	}
	if q.Severity != nil && *q.Severity != "" {
		add("severity", *q.Severity)
	}
	if q.State != nil && *q.State != "" {
		add("state", *q.State)
	}
	if q.Details != nil {
		add("details", *q.Details)
	}
	if q.HackerOneReportID != nil {
		add("hackerone_report_id", *q.HackerOneReportID)
	}
	if q.Bounty != nil {
		add("bounty", *q.Bounty)
	}
	if len(sets) == 0 {
		writeErr(w, 400, "No bug template fields to update")
		return
	}
	sets = append(sets, "updated_at=now()")
	query := fmt.Sprintf(`UPDATE bug_templates SET %s WHERE id=$%d RETURNING to_jsonb(bug_templates)`, strings.Join(sets, ","), n)
	args = append(args, id)
	var raw json.RawMessage
	if err := pg.QueryRowContext(r.Context(), query, args...).Scan(&raw); err != nil {
		if strings.Contains(err.Error(), "duplicate key") || strings.Contains(err.Error(), "unique") {
			writeErr(w, 409, "Bug template name already exists")
			return
		}
		writeErr(w, 404, "Not found")
		return
	}
	writeJSON(w, 200, raw)
}

func (s *Server) deleteBugTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok || id <= 0 {
		writeErr(w, 400, "bad bug template id")
		return
	}
	res, err := pg.ExecContext(r.Context(), `DELETE FROM bug_templates WHERE id=$1`, id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	count, _ := res.RowsAffected()
	if count == 0 {
		writeErr(w, 404, "Not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": id})
}
