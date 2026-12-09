-- HackerOne scope on engagements + bug bounty bugs/templates (ported from ARTEX).
-- scope JSONB shape: {"source":"hackerone","handle":"...","fetched_at":"RFC3339",
--   "in_scope":[{"identifier":"*.example.com","asset_type":"WILDCARD","bounty":true}],
--   "out_scope":[...],"unsupported":0}
-- Empty scope ('{}') means unset: no enforcement. rules = program policy verbatim.
ALTER TABLE engagements ADD COLUMN IF NOT EXISTS hackerone_handle TEXT NOT NULL DEFAULT '';
ALTER TABLE engagements ADD COLUMN IF NOT EXISTS scope JSONB NOT NULL DEFAULT '{}';
ALTER TABLE engagements ADD COLUMN IF NOT EXISTS rules TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS engagement_bugs (
    id BIGSERIAL PRIMARY KEY,
    engagement_id BIGINT NOT NULL REFERENCES engagements(id) ON DELETE CASCADE,
    finding_id BIGINT REFERENCES findings(id) ON DELETE SET NULL,
    title TEXT NOT NULL, asset TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL DEFAULT 'low' CHECK(severity IN ('critical','high','medium','low')),
    state TEXT NOT NULL DEFAULT 'validating' CHECK(state IN ('confirmed','validating','not_confirmed','false_positive')),
    details TEXT NOT NULL DEFAULT '', hackerone_report_id TEXT NOT NULL DEFAULT '', bounty TEXT NOT NULL DEFAULT '',
    created_by BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_engagement_bugs ON engagement_bugs(engagement_id,state,id);

CREATE TABLE IF NOT EXISTS bug_templates (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL DEFAULT '', asset TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL DEFAULT 'low' CHECK(severity IN ('critical','high','medium','low')),
    state TEXT NOT NULL DEFAULT 'validating' CHECK(state IN ('confirmed','validating','not_confirmed','false_positive')),
    details TEXT NOT NULL DEFAULT '', hackerone_report_id TEXT NOT NULL DEFAULT '', bounty TEXT NOT NULL DEFAULT '',
    seed BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO bug_templates(name,title,severity,state,details,seed) SELECT * FROM (VALUES
 ('Reflected XSS','Reflected XSS in {parameter}','medium','validating','## Summary
{what is reflected, in which parameter/path}

## Affected asset
{url}

## Steps to reproduce
1. Send the request with the payload in {parameter}.
2. Observe the payload reflected unencoded in the response.

## Evidence
{request/response or screenshot}

## Impact
{session hijacking, defacement, phishing from a trusted origin}',true),
 ('SQL Injection','SQL Injection in {parameter}','high','validating','## Summary
{injection point and database behavior observed}

## Affected asset
{url}

## Steps to reproduce
1. Send the baseline request.
2. Send the request with a boolean/time-based probe in {parameter} and compare.

## Evidence
{requests, response differences, timing}

## Impact
{data extraction, authentication bypass, possible code execution}',true),
 ('SSRF','Server-Side Request Forgery via {parameter}','high','validating','## Summary
{how the server fetches the supplied URL}

## Affected asset
{url}

## Steps to reproduce
1. Supply an attacker-controlled URL (e.g. an out-of-band listener) in {parameter}.
2. Observe the server-side request arriving at the listener.

## Evidence
{listener log, response content}

## Impact
{internal network access, cloud metadata exposure}',true),
 ('IDOR / Broken Access Control','Insecure Direct Object Reference on {object}','high','validating','## Summary
{object identifier that can be tampered with}

## Affected asset
{url}

## Steps to reproduce
1. As user A, note the object identifier in the request.
2. Replay the same request as user B (or unauthenticated) with user A''s identifier.
3. Observe access to user A''s object.

## Evidence
{both requests and responses}

## Impact
{exposure or modification of other users'' data}',true),
 ('Authentication Bypass','Authentication bypass via {vector}','critical','validating','## Summary
{how authentication is bypassed}

## Affected asset
{url}

## Steps to reproduce
1. {step-by-step reproduction}

## Evidence
{requests, tokens, resulting session}

## Impact
{account takeover, privilege escalation}',true)
) AS v(name,title,severity,state,details,seed)
 WHERE NOT EXISTS (SELECT 1 FROM bug_templates b WHERE b.name=v.name);
