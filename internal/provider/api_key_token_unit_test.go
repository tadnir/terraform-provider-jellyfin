// Copyright IBM Corp. 2021, 2025
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/ThePhaseless/terraform-provider-jellyfin/internal/client"
)

// fakeAPIKeyServer lists, creates and deletes keys as Jellyfin does, giving
// each new key the token "tok-<app>".
func fakeAPIKeyServer(t *testing.T, keys []client.APIKey) (*client.Client, func() []client.APIKey) {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/Auth/Keys":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": keys})
		case r.Method == http.MethodPost && r.URL.Path == "/Auth/Keys":
			app := r.URL.Query().Get("app")
			keys = append(keys, client.APIKey{AccessToken: "tok-" + app, AppName: app})
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/Auth/Keys/"):
			token := strings.TrimPrefix(r.URL.Path, "/Auth/Keys/")
			kept := keys[:0]
			for _, k := range keys {
				if k.AccessToken != token {
					kept = append(kept, k)
				}
			}
			keys = kept
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return client.NewClient(srv.URL, "admin"), func() []client.APIKey {
		mu.Lock()
		defer mu.Unlock()
		return append([]client.APIKey(nil), keys...)
	}
}

func apiKeyState(t *testing.T, r *APIKeyResource, m APIKeyResourceModel) tfsdk.State {
	t.Helper()
	s := schemaOf(r)
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(t.Context()), nil)}
	if d := st.Set(t.Context(), &m); d.HasError() {
		t.Fatal(d)
	}
	return st
}

// TestUnitAPIKeyWithoutTokenInState checks that a key whose token is not
// stored keeps only its SHA-256 in state, is found again by it, and is
// deleted by it.
func TestUnitAPIKeyWithoutTokenInState(t *testing.T) {
	ctx := t.Context()
	c, keys := fakeAPIKeyServer(t, []client.APIKey{{AccessToken: "tok-other", AppName: "other"}})
	r := &APIKeyResource{client: c}
	planned := apiKeyState(t, r, APIKeyResourceModel{
		ID: types.StringUnknown(), AppName: types.StringValue("media"), AccessToken: types.StringUnknown(),
		TokenSHA256: types.StringUnknown(), StoreToken: types.BoolValue(false),
	})

	created := resource.CreateResponse{State: tfsdk.State{Schema: planned.Schema, Raw: planned.Raw}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(planned)}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	var got APIKeyResourceModel
	created.State.Get(ctx, &got)
	if !got.AccessToken.IsNull() || strings.Contains(got.ID.ValueString(), "tok-media") {
		t.Fatalf("state holds the token: id %s, access_token %s", got.ID, got.AccessToken)
	}
	if got.TokenSHA256.ValueString() != apiKeySHA256("tok-media") || got.ID.ValueString() != "sha256:"+apiKeySHA256("tok-media") {
		t.Errorf("state id %s, sha256 %s; want the token's SHA-256", got.ID, got.TokenSHA256)
	}

	read := resource.ReadResponse{State: created.State}
	r.Read(ctx, resource.ReadRequest{State: created.State}, &read)
	if read.Diagnostics.HasError() || read.State.Raw.IsNull() {
		t.Fatalf("read lost the key: %v", read.Diagnostics)
	}

	deleted := resource.DeleteResponse{}
	r.Delete(ctx, resource.DeleteRequest{State: read.State}, &deleted)
	if deleted.Diagnostics.HasError() {
		t.Fatal(deleted.Diagnostics)
	}
	if left := keys(); len(left) != 1 || left[0].AppName != "other" {
		t.Errorf("keys after delete = %v, want only the other key", left)
	}
}

// TestUnitAPIKeyStoreFlagChangeKeepsTheKey checks that turning
// store_access_token off drops the token from state, plans id and
// access_token unknown, and keeps the key.
func TestUnitAPIKeyStoreFlagChangeKeepsTheKey(t *testing.T) {
	ctx := t.Context()
	c, keys := fakeAPIKeyServer(t, []client.APIKey{{AccessToken: "tok-media", AppName: "media"}})
	r := &APIKeyResource{client: c}
	prior := apiKeyState(t, r, APIKeyResourceModel{
		ID: types.StringValue("tok-media"), AppName: types.StringValue("media"), AccessToken: types.StringValue("tok-media"),
		TokenSHA256: types.StringValue(apiKeySHA256("tok-media")), StoreToken: types.BoolValue(true),
	})
	proposed := apiKeyState(t, r, APIKeyResourceModel{
		ID: types.StringValue("tok-media"), AppName: types.StringValue("media"), AccessToken: types.StringValue("tok-media"),
		TokenSHA256: types.StringValue(apiKeySHA256("tok-media")), StoreToken: types.BoolValue(false),
	})

	mp := resource.ModifyPlanResponse{Plan: tfsdk.Plan(proposed)}
	r.ModifyPlan(ctx, resource.ModifyPlanRequest{State: prior, Plan: mp.Plan}, &mp)
	var plan APIKeyResourceModel
	mp.Plan.Get(ctx, &plan)
	if !plan.ID.IsUnknown() || !plan.AccessToken.IsUnknown() {
		t.Fatalf("planned id %s, access_token %s; want both unknown", plan.ID, plan.AccessToken)
	}

	updated := resource.UpdateResponse{State: prior}
	r.Update(ctx, resource.UpdateRequest{State: prior, Plan: mp.Plan}, &updated)
	if updated.Diagnostics.HasError() {
		t.Fatal(updated.Diagnostics)
	}
	var got APIKeyResourceModel
	updated.State.Get(ctx, &got)
	if !got.AccessToken.IsNull() || got.ID.ValueString() != "sha256:"+apiKeySHA256("tok-media") {
		t.Errorf("state id %s, access_token %s; want the SHA-256 id and no token", got.ID, got.AccessToken)
	}
	if len(keys()) != 1 {
		t.Errorf("keys = %v, want the key kept", keys())
	}
}

// TestUnitAPIKeyReadsOldState checks that state written before
// store_access_token existed reads as storing the token.
func TestUnitAPIKeyReadsOldState(t *testing.T) {
	ctx := t.Context()
	c, _ := fakeAPIKeyServer(t, []client.APIKey{{AccessToken: "tok-media", AppName: "media"}})
	r := &APIKeyResource{client: c}
	old := apiKeyState(t, r, APIKeyResourceModel{
		ID: types.StringValue("tok-media"), AppName: types.StringValue("media"), AccessToken: types.StringValue("tok-media"),
		TokenSHA256: types.StringNull(), StoreToken: types.BoolNull(),
	})
	read := resource.ReadResponse{State: old}
	r.Read(ctx, resource.ReadRequest{State: old}, &read)
	var got APIKeyResourceModel
	read.State.Get(ctx, &got)
	if !got.StoreToken.ValueBool() || got.AccessToken.ValueString() != "tok-media" || got.TokenSHA256.ValueString() != apiKeySHA256("tok-media") {
		t.Errorf("read %+v, want the token kept and its SHA-256 added", got)
	}
	var sum types.String
	read.State.GetAttribute(ctx, path.Root("access_token_sha256"), &sum)
	if sum.IsNull() {
		t.Error("access_token_sha256 not set")
	}
}

func TestUnitEphemeralAPIKey(t *testing.T) {
	keys := []client.APIKey{
		{AccessToken: "tok-a", AppName: "media"},
		{AccessToken: "tok-b", AppName: "shared"},
		{AccessToken: "tok-c", AppName: "shared"},
	}
	cases := []struct {
		name, sum, app, want, problem string
	}{
		{"by sha256", apiKeySHA256("tok-c"), "", "tok-c", ""},
		{"by unique app", "", "media", "tok-a", ""},
		{"by shared app", "", "shared", "", "2 API keys"},
		{"unknown app", "", "missing", "", "No API key has the app name"},
		{"unknown sha256", apiKeySHA256("nope"), "", "", "No API key has an access token"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, problem := ephemeralAPIKey(keys, c.sum, c.app)
			switch {
			case c.want != "" && (got == nil || got.AccessToken != c.want):
				t.Errorf("got %v (%s), want %s", got, problem, c.want)
			case c.want == "" && (got != nil || !strings.Contains(problem, c.problem)):
				t.Errorf("got %v, problem %q, want none and %q", got, problem, c.problem)
			}
			if strings.Contains(problem, "tok-") {
				t.Errorf("problem %q reveals a token", problem)
			}
		})
	}
}
