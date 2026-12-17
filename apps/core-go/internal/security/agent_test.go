package security

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func agentFixture(t *testing.T) *securityFixture {
	return newFixture(t, func(_ *Options) {
		// The fixture clock must stay in control: tests advance it with
		// f.clock.Add to exercise expiry and step-up windows.
	}, func(_ *http.ServeMux, s *Service) {
		s.SetAgentOperations([]AgentOperationPermission{{Name: "content.read", Capability: "content.read", ReadOnly: true}, {Name: "content.save", Capability: "content.write"}, {Name: "settings.read", Capability: "settings.manage", ReadOnly: true}})
	})
}
func createTestGrant(t *testing.T, f *securityFixture, c *http.Client) (string, string, string) {
	t.Helper()
	login := f.login(c, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf := login.data["csrfToken"].(string)
	body := map[string]any{"name": "Synthetic assistant", "operations": []string{"content.read", "content.save"}, "contentScope": "own", "contentIds": []string{}, "targetIds": []string{}, "storagePolicyIds": []string{}, "maxUploadBytes": 1024, "maxBatchItems": 5, "expiresAt": f.s.stamp(f.s.nowTime().Add(time.Hour))}
	requireCode(t, f.request(c, "POST", "/api/admin/agent-grants", body, ""), 403, "CSRF")
	result := f.request(c, "POST", "/api/admin/agent-grants", body, csrf)
	requireStatus(t, result, 201)
	return result.data["grant"].(map[string]any)["id"].(string), result.data["token"].(string), csrf
}
func authenticateTestToken(f *securityFixture, token string) (*Principal, error) {
	r := httptest.NewRequest("GET", "/api/agent/v1/context", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return f.s.AuthenticateAgent(r)
}
func TestAgentGrantInvalidUpdateScopeReturnsValidationWithoutCreatingGrant(t *testing.T) {
	f := agentFixture(t)
	client := f.client()
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	body := map[string]any{"name": "Invalid update grant", "operations": []string{"content.read"}, "contentScope": "own", "expiresAt": f.s.stamp(f.s.nowTime().Add(time.Hour)), "updateScope": map[string]any{"sourceIds": []string{"source-a"}, "releaseKinds": []string{"system"}, "channels": []string{"stable"}, "maxDownloadBytes": 1024, "maxProbeBytes": 1024, "allowedRepairActions": []string{"restart-core"}}}
	result := f.request(client, "POST", "/api/admin/agent-grants", body, login.data["csrfToken"].(string))
	requireStatus(t, result, 400)
	row, err := f.db.One(t.Context(), "SELECT count(*) AS n FROM agent_grants")
	if err != nil || row.Int("n") != 0 {
		t.Fatalf("invalid grant persisted: %v", err)
	}
}
func TestAgentPATScopeRevocationAndSessionIsolation(t *testing.T) {
	f := agentFixture(t)
	client := f.client()
	id, token, csrf := createTestGrant(t, f, client)
	p, e := authenticateTestToken(f, token)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	if p.TokenHash != "" || p.CSRFToken != "" {
		t.Fatal("machine simulated session")
	}
	if e = f.s.AuthorizeAgentOperation(ctx, p, "settings.read"); e == nil {
		t.Fatal("scope escaped")
	}
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{}); e == nil {
		t.Fatal("operation required")
	}
	p.AgentOperation = "content.read"
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.Authorize(ctx, p, "content.read", Resource{ContentID: "unowned"}); e == nil {
		t.Fatal("ownership escaped")
	}
	p.StepUpTime = f.s.now()
	p.AuthMethod = "passkey"
	if e = f.s.RequireStepUp(ctx, p); e == nil {
		t.Fatal("forged stepup accepted")
	}
	p.AgentApprovalID = "unverified"
	if e = f.s.RequireStepUp(ctx, p); e == nil {
		t.Fatal("forged approval accepted")
	}
	req := httptest.NewRequest("GET", "/api/admin/session", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.s.Require(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("PAT accepted by browser route") })).ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	listed := f.request(client, "GET", "/api/admin/agent-grants", nil, "")
	encoded, _ := json.Marshal(listed.raw)
	if strings.Contains(string(encoded), token) || strings.Contains(string(encoded), "token_hash") {
		t.Fatal("secret listed")
	}
	requireStatus(t, f.request(client, "DELETE", "/api/admin/agent-grants/"+id, nil, csrf), 200)
	if _, e = authenticateTestToken(f, token); e == nil {
		t.Fatal("revoked token accepted")
	}
	if _, e = f.s.Recheck(ctx, p); e == nil {
		t.Fatal("captured principal survived revocation")
	}
}
func TestAgentPATAccountInstanceExpiryAndLimits(t *testing.T) {
	for _, change := range []string{"account", "instance", "expiry", "role"} {
		t.Run(change, func(t *testing.T) {
			f := agentFixture(t)
			_, token, _ := createTestGrant(t, f, f.client())
			p, e := authenticateTestToken(f, token)
			if e != nil {
				t.Fatal(e)
			}
			p.AgentOperation = "content.save"
			if ok, e := f.s.Can(context.Background(), p, "content.write", Resource{UploadBytes: 1025}); e != nil || ok {
				t.Fatal("upload limit ignored", e)
			}
			switch change {
			case "account":
				p.AccountID = "another"
			case "instance":
				f.exec("UPDATE ops_settings SET instance_id='another-instance'")
			case "expiry":
				f.clock.Add(3601)
			case "role":
				f.exec("UPDATE account_profiles SET role='author',permissions_version=permissions_version+1 WHERE account_id=?", p.AccountID)
			}
			if _, e = f.s.Recheck(context.Background(), p); e == nil {
				t.Fatal("changed boundary accepted")
			}
		})
	}
}
func TestAgentGrantBrowserStepUpAndCrossAccount(t *testing.T) {
	f := agentFixture(t)
	owner := f.client()
	id, _, csrf := createTestGrant(t, f, owner)
	f.clock.Add(301)
	requireCode(t, f.request(owner, "DELETE", "/api/admin/agent-grants/"+id, nil, csrf), 403, "STEP_UP_REQUIRED")
	login := f.login(owner, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf = login.data["csrfToken"].(string)
	created := f.request(owner, "POST", "/api/admin/accounts", map[string]any{"username": "synthetic-author", "password": testPassword, "currentPassword": testPassword, "role": "author"}, csrf)
	requireStatus(t, created, 201)
	author := f.client()
	login = f.login(author, "synthetic-author", testPassword)
	requireStatus(t, login, 200)
	requireCode(t, f.request(author, "DELETE", "/api/admin/agent-grants/"+id, nil, login.data["csrfToken"].(string)), 404, "NOT_FOUND")
	listed := f.request(author, "GET", "/api/admin/agent-grants", nil, "")
	encoded, _ := json.Marshal(listed.raw)
	if strings.Contains(string(encoded), id) {
		t.Fatal("another account grant leaked")
	}
}

func TestAgentJobRetainsDelegationAndRejectsRevocation(t *testing.T) {
	f := agentFixture(t)
	_, token, _ := createTestGrant(t, f, f.client())
	p, e := authenticateTestToken(f, token)
	if e != nil {
		t.Fatal(e)
	}
	p.AgentOperation = "content.read"
	ctx := context.Background()
	if e = f.s.BindAgentJob(ctx, p, "test", "job"); e != nil {
		t.Fatal(e)
	}
	browser, e := f.s.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	worker, e := f.s.RecheckAgentJob(ctx, browser, "test", "job")
	if e != nil {
		t.Fatal(e)
	}
	if worker.AgentGrantID != p.AgentGrantID || worker.TokenHash != "" {
		t.Fatal("job lost machine identity")
	}
	if e = f.s.BindAgentJob(ctx, browser, "test", "job"); e != nil {
		t.Fatal(e)
	}
	f.exec("UPDATE agent_grants SET revoked_at=? WHERE id=?", f.s.now(), p.AgentGrantID)
	if _, e = f.s.RecheckAgentJob(ctx, browser, "test", "job"); e == nil {
		t.Fatal("revoked machine job converted to browser job")
	}
}
