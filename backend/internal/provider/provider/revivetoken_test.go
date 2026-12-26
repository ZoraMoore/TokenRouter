package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// The service returns separate identifiers for account archives and accepted
// operations. Keep those identifiers different in every wire-level assertion.
const (
	revivetokenTestAccountID   = "a123456789abcdef0123456789abcdef"
	revivetokenTestOperationID = "c123456789abcdef0123456789abcdef"
	revivetokenTestKey         = "tokenrouter:26cd2444-ca25-424e-a38e-1ed9b4be6218:relogin"
)

// TestReviveTokenFindsTwelveIndependentWorkspaces returns all memberships for
// one email even when filters were supplied. Discovery must send the selected
// binding filters and locally choose its exact workspace and user identity.
func TestReviveTokenFindsTwelveIndependentWorkspaces(t *testing.T) {
	var archives []providercore.ReviveAccount
	for i := int64(1); i <= 12; i++ {
		archives = append(archives, providercore.ReviveAccount{
			ID: fmt.Sprintf("%032x", i), Email: "acct@example.org", ProviderID: &i,
			WorkspaceID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), ChatGPTUserID: "user-a",
		})
	}
	var expected providercore.ReviveAccountIdentity
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, expected.Email, r.URL.Query().Get("email"))
		require.Equal(t, fmt.Sprint(expected.ProviderID), r.URL.Query().Get("provider_id"))
		require.Equal(t, expected.WorkspaceID, r.URL.Query().Get("workspace_id"))
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": len(archives), "items": archives}))
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	for _, archive := range archives {
		expected = providercore.ReviveAccountIdentity{
			Email: archive.Email, ProviderID: *archive.ProviderID,
			WorkspaceID: archive.WorkspaceID, ChatGPTUserID: archive.ChatGPTUserID,
		}
		id, err := client.FindAccount(t.Context(), expected)
		require.NoError(t, err)
		require.Equal(t, archive.ID, id)
	}
}

// TestReviveTokenRejectsAmbiguousOrChangedIdentity exercises duplicate
// bindings, partial workspace IDs, missing users, and changing archive identity.
// Every rejected lookup must finish before a pool mutation can be submitted.
func TestReviveTokenRejectsAmbiguousOrChangedIdentity(t *testing.T) {
	for _, scenario := range []string{"duplicate binding", "incomplete page", "zero total with rows", "conflicting aliases", "wrong provider", "workspace prefix", "wrong user", "missing user", "identity changes across pages", "email changes across pages", "total changes across pages"} {
		t.Run(scenario, func(t *testing.T) {
			providerID := int64(7)
			archive := providercore.ReviveAccount{
				ID: revivetokenTestAccountID, Email: "acct@example.org", ProviderID: &providerID,
				WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user-a",
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, http.MethodGet, r.Method)
				item := archive
				total := 1
				switch scenario {
				case "incomplete page":
					total = 2
				case "zero total with rows":
					total = 0
				case "conflicting aliases":
					item.AccountID = "b123456789abcdef0123456789abcdef"
				case "wrong provider":
					other := int64(8)
					item.ProviderID = &other
				case "workspace prefix":
					item.WorkspaceID = "00000000"
				case "wrong user":
					item.ChatGPTUserID = "user-b"
				case "missing user":
					item.ChatGPTUserID = ""
				case "identity changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						item.WorkspaceID = "00000000-0000-4000-8000-000000000008"
					}
				case "email changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						item.Email = "another@example.org"
					}
				case "total changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						total = 102
					}
				}
				items := []providercore.ReviveAccount{item}
				if total > revivePageSize && r.URL.Query().Get("page") == "1" {
					items = fullReviveTestPage(item)
				}
				if scenario == "duplicate binding" {
					item.ID = "b123456789abcdef0123456789abcdef"
					items = append(items, item)
					total = 2
				}
				require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": total, "items": items}))
			}))
			defer srv.Close()
			client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
			id, err := client.FindAccount(t.Context(), providercore.ReviveAccountIdentity{
				Email: archive.Email, ProviderID: providerID, WorkspaceID: archive.WorkspaceID, ChatGPTUserID: archive.ChatGPTUserID,
			})
			require.Error(t, err)
			require.Empty(t, id)
		})
	}
}

// TestReviveTokenRejectsIncompleteLookup sends identities missing one required
// field. Validation must reject each input before making an HTTP request or
// transmitting the configured service credential.
func TestReviveTokenRejectsIncompleteLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid identity reached archive HTTP discovery")
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	for _, identity := range []providercore.ReviveAccountIdentity{
		{Email: "acct@example.org", WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user"},
		{Email: "acct@example.org", ProviderID: 7, ChatGPTUserID: "user"},
		{Email: "acct@example.org", ProviderID: 7, WorkspaceID: "00000000-0000-4000-8000-000000000007"},
		{Email: "acct@example.org", ProviderID: 7, WorkspaceID: "00000000", ChatGPTUserID: "user"},
		{Email: "acct@example.org", ProviderID: 7, WorkspaceID: "00000000-0000-0000-0000-000000000000", ChatGPTUserID: "user"},
		{Email: "not-an-email", ProviderID: 7, WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user"},
	} {
		id, err := client.FindAccount(t.Context(), identity)
		require.ErrorContains(t, err, "身份")
		require.Empty(t, id)
	}
}

// TestReviveTokenOtherWorkspaceChangesDoNotReplaceSelectedIdentity changes an
// unrelated workspace between result pages. Its identity is independent of the
// selected archive and must leave that archive's complete binding match intact.
func TestReviveTokenOtherWorkspaceChangesDoNotReplaceSelectedIdentity(t *testing.T) {
	providerID, otherID := int64(7), int64(8)
	wanted := providercore.ReviveAccount{
		ID: revivetokenTestAccountID, Email: "acct@example.org", ProviderID: &providerID,
		WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user-a",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other := providercore.ReviveAccount{
			ID: "b123456789abcdef0123456789abcdef", Email: wanted.Email, ProviderID: &otherID,
			WorkspaceID: "00000000-0000-4000-8000-000000000008", ChatGPTUserID: "user-a",
		}
		if r.URL.Query().Get("page") == "2" {
			other.WorkspaceID = "00000000-0000-4000-8000-000000000009"
		}
		items := []providercore.ReviveAccount{other, wanted}
		if r.URL.Query().Get("page") == "1" {
			items = fullReviveTestPage(other, wanted)
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": 102, "items": items}))
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	id, err := client.FindAccount(t.Context(), providercore.ReviveAccountIdentity{
		Email: wanted.Email, ProviderID: providerID, WorkspaceID: wanted.WorkspaceID, ChatGPTUserID: wanted.ChatGPTUserID,
	})
	require.NoError(t, err)
	require.Equal(t, wanted.ID, id)
}

// TestReviveTokenFindsUniqueExactBindingAcrossPages repeats one matching archive
// on two result pages beside an unrelated email. Stable repeated rows must
// resolve to one complete binding rather than create a duplicate error.
func TestReviveTokenFindsUniqueExactBindingAcrossPages(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" || r.URL.Query().Get("email") != "user+2@example.org" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("page") {
		case "1":
			items := fullReviveTestPage(providercore.ReviveAccount{
				AccountID: revivetokenTestAccountID,
				Email:     "USER+2@EXAMPLE.ORG", ProviderID: new(int64(7)), WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user",
			})
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"total": 102, "items": items}}))
		case "2":
			_, _ = io.WriteString(w, `{"total":102,"items":[{"account_id":"`+revivetokenTestAccountID+`","email":"user+2@example.org","provider_id":7,"workspace_id":"00000000-0000-4000-8000-000000000007","chatgpt_user_id":"user"},{"account_id":"b123456789abcdef0123456789abcdef","email":"anotheruser+2@example.org"}]}`)
		default:
			http.Error(w, "bad page", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "test-secret", http: srv.Client()}
	id, err := client.FindAccount(ctx, providercore.ReviveAccountIdentity{Email: "user+2@example.org", ProviderID: 7, WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user"})
	require.NoError(t, err)
	require.Equal(t, revivetokenTestAccountID, id)
}

// TestReviveTokenCredentialOnlyProtocol simulates an acceptance lost after
// submission. Both POSTs use identical JSON and a single idempotency key.
// Only the server-provided same-origin path receives the subsequent poll.
func TestReviveTokenCredentialOnlyProtocol(t *testing.T) {
	target := reviveTestIdentity()
	path := "/api/v1/operations/" + revivetokenTestOperationID
	var submits, polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, r.Header.Get("Authorization") == "Bearer fixture", "missing fixture authentication")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/accounts":
			assert.Equal(t, "1", r.URL.Query().Get("page"))
			assert.Equal(t, "100", r.URL.Query().Get("page_size"))
			assert.Equal(t, "123", r.URL.Query().Get("provider_id"))
			assert.Equal(t, target.Email, r.URL.Query().Get("email"))
			assert.Contains(t, r.URL.RawQuery, "%2B")
			assert.Equal(t, target.WorkspaceID, r.URL.Query().Get("workspace_id"))
			_, _ = fmt.Fprintf(w, `{"total":1,"items":[{"account_id":%q,"provider_id":123,"email":%q,"chatgpt_account_id":%q,"chatgpt_user_id":"user-a"}]}`, revivetokenTestAccountID, target.Email, target.WorkspaceID)
		case "POST /api/v1/accounts/" + revivetokenTestAccountID + "/relogins":
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			assert.True(t, r.Header.Get("Idempotency-Key") == revivetokenTestKey, "changed submission key")
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"provider_id":123,"workspace_id":%q,"chatgpt_user_id":"user-a"}`, target.WorkspaceID), string(data))
			if submits.Add(1) == 1 {
				// The advertised body size makes net/http report unexpected EOF
				// after the service has already accepted the original POST.
				w.Header().Set("Content-Length", "300")
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{"operation_id":`)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"operation_id":%q,"provider_id":123,"mode":"update_credentials","status_url":%q}`, revivetokenTestOperationID, path)
		case "GET " + path:
			polls.Add(1)
			assert.Empty(t, r.Header.Get("Idempotency-Key"))
			_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"kind":"sync","mode":"update_credentials","provider_id":123,"status":"succeeded"}}`, revivetokenTestOperationID)
		default:
			t.Error("unexpected mutation or polling endpoint")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture", http: srv.Client()}
	id, err := client.FindAccount(t.Context(), target)
	require.NoError(t, err)
	_, err = client.Relogin(t.Context(), id, target, revivetokenTestKey)
	require.ErrorContains(t, err, "重试")
	accepted, err := client.Relogin(t.Context(), id, target, revivetokenTestKey)
	require.NoError(t, err)
	require.Equal(t, path, accepted.StatusURL)
	op, err := client.GetOperation(t.Context(), accepted.ID, accepted.StatusURL)
	require.NoError(t, err)
	require.Equal(t, "succeeded", op.State)
	require.Equal(t, "sync", op.Kind)
	require.Equal(t, providercore.ReloginMode, op.Mode)
	require.Equal(t, target.ProviderID, op.ProviderID)
	require.EqualValues(t, 2, submits.Load())
	require.EqualValues(t, 1, polls.Load())
}

// TestReviveTokenRejectsUnexpectedAcknowledgements covers mismatched IDs,
// malformed locations and a successful status other than 202. No invalid
// acknowledgement may be followed with the server's bearer credential.
func TestReviveTokenRejectsUnexpectedAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		id         int64
		mode, path string
	}{
		{"wrong status", 200, 123, "update_credentials", "/api/v1/operations/" + revivetokenTestOperationID},
		{"different provider", 202, 8, "update_credentials", "/api/v1/operations/" + revivetokenTestOperationID},
		{"import", 202, 123, "import", "/api/v1/operations/" + revivetokenTestOperationID},
		{"wrong operation", 202, 123, "update_credentials", "/api/v1/operations/" + revivetokenTestAccountID},
		{"foreign origin", 202, 123, "update_credentials", "https://example.invalid/api/v1/operations/" + revivetokenTestOperationID},
		{"missing path", 202, 123, "update_credentials", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"operation_id":%q,"provider_id":%d,"mode":%q,"status_url":%q}`, revivetokenTestOperationID, tc.id, tc.mode, tc.path)
			}))
			defer srv.Close()
			client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture", http: srv.Client()}
			_, err := client.Relogin(t.Context(), revivetokenTestAccountID, reviveTestIdentity(), revivetokenTestKey)
			require.Error(t, err)
			if tc.name == "foreign origin" {
				_, err = client.GetOperation(t.Context(), revivetokenTestOperationID, tc.path)
				require.Error(t, err)
			}
		})
	}
}

// TestReviveTokenClassifiesErrorsWithoutPrivateValues feeds client errors
// and the legacy upgrade conflict to the new endpoint. Every error must
// stop or defer explicitly without sending a second request or exposing secrets.
func TestReviveTokenClassifiesErrorsWithoutPrivateValues(t *testing.T) {
	for _, tc := range []struct {
		status       int
		code, reason string
	}{
		{409, "RELOGIN_PROTOCOL_UPGRADE_REQUIRED", "更新 TokenRouter 后端"},
		{409, "RELOGIN_TARGET_CHANGED", "重新预检"},
		{422, "RELOGIN_TARGET_REQUIRED", "核对档案"},
		{404, "RELOGIN_PROVIDER_NOT_FOUND", "原提供商不存在"},
		{409, "IDENTITY_MISMATCH", "不匹配"},
		{409, "ACCOUNT_BUSY", "其他操作"},
		{409, "SUPERSEDED", "更新的授权"},
		{401, "", "401"},
		{403, "", "403"},
		{422, "", "422"},
		{429, "", "限流"},
		{503, "", "重试"},
	} {
		t.Run(fmt.Sprint(tc.status)+tc.code, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.True(t, strings.HasSuffix(r.URL.Path, "/relogins"))
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"detail":{"code":%q,"message":"password=private-marker cookie=private-marker"}}`, tc.code)
			}))
			defer srv.Close()
			client := &ReviveClient{baseURL: srv.URL, apiKey: "private-marker", http: srv.Client()}
			_, err := client.Relogin(t.Context(), revivetokenTestAccountID, reviveTestIdentity(), revivetokenTestKey)
			require.Error(t, err)
			require.False(t, strings.Contains(err.Error(), "private-marker"))
			require.ErrorContains(t, err, tc.reason)
			if tc.code != "" {
				require.ErrorContains(t, err, tc.code)
			}
			require.EqualValues(t, 1, calls.Load())
		})
	}
}

// TestReviveTokenSanitizesLastError exercises structured and string failure
// responses. Operators see known actionable reasons while raw credentials
// disappear from both the public error and the decoded operation.
func TestReviveTokenSanitizesLastError(t *testing.T) {
	for _, tc := range []struct{ raw, reason string }{
		{`"invalid_grant"`, "invalid_grant"},
		{`{"code":"SUPERSEDED","message":"password=private-marker"}`, "SUPERSEDED"},
		{`"invalid_token access_token=private-marker cookie=private-marker"`, "脱敏"},
		{`{"message":"Bearer private-marker"}`, "脱敏"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"id":%q,"provider_id":123,"mode":"update_credentials","kind":"sync","state":"failed","last_error":%s}`, revivetokenTestOperationID, tc.raw)
		}))
		client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture", http: srv.Client()}
		op, err := client.GetOperation(t.Context(), revivetokenTestOperationID, "/api/v1/operations/"+revivetokenTestOperationID)
		srv.Close()
		require.NoError(t, err)
		require.False(t, strings.Contains(op.PublicError, "private-marker"))
		require.Contains(t, op.PublicError, tc.reason)
		require.Empty(t, op.LastError)
	}
}

// reviveTestIdentity supplies an exact address containing an encoded plus sign.
func reviveTestIdentity() providercore.ReviveAccountIdentity {
	return providercore.ReviveAccountIdentity{
		Email: "user+2@example.org", ProviderID: 123,
		WorkspaceID: "12345678-1234-4456-8123-456789012345", ChatGPTUserID: "user-a",
	}
}

// fullReviveTestPage completes a first page with unrelated archive IDs.
// Multi-page checks should exercise the second response, while separate
// malformed-response tests cover shorter pages and inconsistent totals.
func fullReviveTestPage(items ...providercore.ReviveAccount) []providercore.ReviveAccount {
	for len(items) < revivePageSize {
		id := int64(len(items) + 100)
		items = append(items, providercore.ReviveAccount{
			AccountID: fmt.Sprintf("%032x", id), ProviderID: &id, Email: "another@example.org",
			WorkspaceID: fmt.Sprintf("00000000-0000-4000-8000-%012d", id), ChatGPTUserID: "user",
		})
	}
	return items
}

// TestReviveTokenClientHidesKey checks ordinary and Go-syntax formatting.
// A failed assertion or structured diagnostic must not print the bearer credential.
func TestReviveTokenClientHidesKey(t *testing.T) {
	client := NewReviveClient("private-fixture-marker")
	text := fmt.Sprintf("%v %+v %#v", client, client, client)
	require.False(t, strings.Contains(text, "private-fixture-marker"), "client diagnostic exposed the credential")
}
