// Copyright IBM Corp. 2021, 2025
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/ThePhaseless/terraform-provider-jellyfin/internal/client"
)

// fakePluginConfigServer serves stored and replaces it with every post, as Jellyfin
// does, recording the posted bodies.
func fakePluginConfigServer(t *testing.T, stored string) (*client.Client, *string, *[]string) {
	t.Helper()
	var posts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, stored)
		case http.MethodPost:
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			posts = append(posts, string(b))
			stored = string(b)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return client.NewClient(srv.URL, "k"), &stored, &posts
}

func pluginConfigurationRequest(t *testing.T, r *PluginConfigurationResource, configuration, writeOnly string, merge bool) (tfsdk.Plan, tfsdk.Config, tfsdk.State) {
	t.Helper()
	ctx := t.Context()
	s := schemaOf(r)
	null := tftypes.NewValue(s.Type().TerraformType(ctx), nil)
	model := PluginConfigurationResourceModel{
		ID:            types.StringUnknown(),
		PluginID:      types.StringValue("sso"),
		Configuration: jsontypes.NewNormalizedValue(configuration),
		Merge:         types.BoolValue(merge),
		WriteOnly:     types.StringNull(),
		WOVersion:     types.Int64Null(),
	}
	plan := tfsdk.Plan{Schema: s, Raw: null}
	if d := plan.Set(ctx, &model); d.HasError() {
		t.Fatal(d)
	}
	if writeOnly != "" {
		model.WriteOnly = types.StringValue(writeOnly)
		model.WOVersion = types.Int64Value(1)
	}
	// A configuration holds what was written, write-only values included.
	configured := tfsdk.State{Schema: s, Raw: null}
	if d := configured.Set(ctx, &model); d.HasError() {
		t.Fatal(d)
	}
	return plan, tfsdk.Config{Schema: s, Raw: configured.Raw}, tfsdk.State{Schema: s, Raw: null}
}

func decodeForTest(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestUnitPluginConfigurationMergeKeepsUnmanagedKeys checks that merge mode
// keeps keys set outside Terraform, that the write-only part reaches the
// plugin, and that neither reaches state.
func TestUnitPluginConfigurationMergeKeepsUnmanagedKeys(t *testing.T) {
	ctx := t.Context()
	c, stored, _ := fakePluginConfigServer(t, `{"Providers": {"example": {"Enabled": false, "Links": ["https://a.example"], "Secret": "old"}}, "Other": 1}`)
	r := &PluginConfigurationResource{client: c}
	plan, config, state := pluginConfigurationRequest(t, r,
		`{"Providers": {"example": {"Enabled": true}}}`,
		`{"Providers": {"example": {"Secret": "s3cret"}}}`, true)

	created := resource.CreateResponse{State: state}
	r.Create(ctx, resource.CreateRequest{Plan: plan, Config: config}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}

	got := decodeForTest(t, *stored)
	providers, _ := got["Providers"].(map[string]any)
	example, _ := providers["example"].(map[string]any)
	if example["Enabled"] != true || example["Secret"] != "s3cret" || got["Other"] != float64(1) {
		t.Errorf("stored = %s, want Enabled true, the new secret and Other kept", *stored)
	}
	if links, _ := example["Links"].([]any); len(links) != 1 {
		t.Errorf("stored = %s, want the unmanaged Links kept", *stored)
	}

	var m PluginConfigurationResourceModel
	if d := created.State.Get(ctx, &m); d.HasError() {
		t.Fatal(d)
	}
	if strings.Contains(m.Configuration.ValueString(), "s3cret") || strings.Contains(m.Configuration.ValueString(), "Links") {
		t.Errorf("state configuration_json = %s, want only the managed keys", m.Configuration.ValueString())
	}
	if !m.WriteOnly.IsNull() {
		t.Errorf("state %s = %s, want null", pluginConfigurationWriteOnly, m.WriteOnly)
	}
}

// TestUnitPluginConfigurationReplaceSendsWriteOnly checks that without merge
// the posted configuration is configuration_json with the write-only part
// added, and nothing the plugin had before.
func TestUnitPluginConfigurationReplaceSendsWriteOnly(t *testing.T) {
	ctx := t.Context()
	c, _, posts := fakePluginConfigServer(t, `{"Unmanaged": true}`)
	r := &PluginConfigurationResource{client: c}
	plan, config, state := pluginConfigurationRequest(t, r, `{"Url": "https://example.com"}`, `{"ApiKey": "k1"}`, false)

	created := resource.CreateResponse{State: state}
	r.Create(ctx, resource.CreateRequest{Plan: plan, Config: config}, &created)
	if created.Diagnostics.HasError() {
		t.Fatal(created.Diagnostics)
	}
	if len(*posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(*posts))
	}
	got := decodeForTest(t, (*posts)[0])
	if len(got) != 2 || got["Url"] != "https://example.com" || got["ApiKey"] != "k1" {
		t.Errorf("posted %s, want Url and ApiKey only", (*posts)[0])
	}
}

func TestUnitPluginConfigurationCombined(t *testing.T) {
	cases := []struct {
		name, configuration, writeOnly, err string
	}{
		{"nested secret beside managed keys", `{"A": {"B": 1}}`, `{"A": {"C": "x"}}`, ""},
		{"new top-level key", `{"A": 1}`, `{"B": "x"}`, ""},
		{"same leaf", `{"A": {"B": 1}}`, `{"A": {"B": 2}}`, `"A.B"`},
		{"object over a value", `{"A": 1}`, `{"A": {"B": 2}}`, `"A"`},
		{"list", `{"A": [1]}`, `{"A": [2]}`, `"A"`},
		{"not an object", `[1]`, ``, "want a JSON object"},
		{"write-only not an object", `{}`, `"x"`, "want a JSON object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := combinedConfiguration(c.configuration, c.writeOnly)
			switch {
			case c.err == "" && err != nil:
				t.Errorf("error %v, want none", err)
			case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
				t.Errorf("error %v, want one naming %s", err, c.err)
			}
		})
	}
}

// TestUnitPluginConfigurationValidateConfig checks that an overlap is
// reported at plan time.
func TestUnitPluginConfigurationValidateConfig(t *testing.T) {
	ctx := t.Context()
	r := &PluginConfigurationResource{}
	_, config, _ := pluginConfigurationRequest(t, r, `{"A": {"B": 1}}`, `{"A": {"B": 2}}`, false)
	var resp resource.ValidateConfigResponse
	r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: config}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Error("want an error for a key set twice")
	}

	_, config, _ = pluginConfigurationRequest(t, r, `{"A": {"B": 1}}`, `{"A": {"C": 2}}`, true)
	resp = resource.ValidateConfigResponse{}
	r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: config}, &resp)
	if resp.Diagnostics.HasError() {
		t.Error(resp.Diagnostics)
	}
}
