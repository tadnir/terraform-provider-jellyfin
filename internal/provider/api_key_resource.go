// Copyright IBM Corp. 2021, 2025
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/ThePhaseless/terraform-provider-jellyfin/internal/client"
)

var (
	_ resource.Resource                = &APIKeyResource{}
	_ resource.ResourceWithImportState = &APIKeyResource{}
	_ resource.ResourceWithModifyPlan  = &APIKeyResource{}
)

// NewAPIKeyResource creates a new API key resource.
func NewAPIKeyResource() resource.Resource {
	return &APIKeyResource{}
}

// APIKeyResource defines the resource implementation.
type APIKeyResource struct {
	client *client.Client
}

// APIKeyResourceModel describes the resource data model.
type APIKeyResourceModel struct {
	ID          types.String `tfsdk:"id"`
	AppName     types.String `tfsdk:"app_name"`
	AccessToken types.String `tfsdk:"access_token"`
	TokenSHA256 types.String `tfsdk:"access_token_sha256"`
	StoreToken  types.Bool   `tfsdk:"store_access_token"`
}

// apiKeySHA256 returns the hex SHA-256 of an access token, which names a key
// without revealing it.
func apiKeySHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// storesToken reports whether the model keeps the access token in state; a
// state written before store_access_token existed does.
func (m APIKeyResourceModel) storesToken() bool {
	return m.StoreToken.IsNull() || m.StoreToken.IsUnknown() || m.StoreToken.ValueBool()
}

// setKey fills the model from key, keeping the token in state only when the
// model stores it.
func (m *APIKeyResourceModel) setKey(key client.APIKey) {
	m.AppName = types.StringValue(key.AppName)
	m.TokenSHA256 = types.StringValue(apiKeySHA256(key.AccessToken))
	if m.storesToken() {
		m.StoreToken = types.BoolValue(true)
		m.AccessToken = types.StringValue(key.AccessToken)
		m.ID = types.StringValue(key.AccessToken)
		return
	}
	m.AccessToken = types.StringNull()
	m.ID = types.StringValue("sha256:" + m.TokenSHA256.ValueString())
}

// findKey returns the key the model names: by its access token when state
// holds one, else by the token's SHA-256.
func (m APIKeyResourceModel) findKey(keys []client.APIKey) *client.APIKey {
	token, sum := m.AccessToken.ValueString(), m.TokenSHA256.ValueString()
	for i := range keys {
		if token != "" && keys[i].AccessToken == token || token == "" && sum != "" && apiKeySHA256(keys[i].AccessToken) == sum {
			return &keys[i]
		}
	}
	return nil
}

func (r *APIKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_key"
}

func (r *APIKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an API key in Jellyfin. API keys provide authentication tokens for " +
			"external applications to access the Jellyfin API.",
		MarkdownDescription: "Manages an API key in Jellyfin. API keys provide authentication tokens for " +
			"external applications to access the Jellyfin API.",
		Attributes: map[string]schema.Attribute{
			"app_name": schema.StringAttribute{
				Description:         "The application name for the API key. Defaults to Terraform.",
				MarkdownDescription: "The application name for the API key. Defaults to `Terraform`.",
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("Terraform"),
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"id": schema.StringAttribute{
				Description:         "The API key resource identifier: the access token, or `sha256:` and its SHA-256 when `store_access_token` is false.",
				MarkdownDescription: "The API key resource identifier: the access token, or `sha256:` and its SHA-256 when `store_access_token` is false.",
				Computed:            true,
				Sensitive:           true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"access_token": schema.StringAttribute{
				Description:         "The generated access token (API key). This is set by Jellyfin upon creation. Null when `store_access_token` is false.",
				MarkdownDescription: "The generated access token (API key). This is set by Jellyfin upon creation. Null when `store_access_token` is false.",
				Computed:            true,
				Sensitive:           true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"access_token_sha256": schema.StringAttribute{
				Description:         "The hex SHA-256 of the access token, which names the key without revealing it, for example to the `jellyfin_api_key` ephemeral resource.",
				MarkdownDescription: "The hex SHA-256 of the access token, which names the key without revealing it, for example to the `jellyfin_api_key` ephemeral resource.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"store_access_token": schema.BoolAttribute{
				Description: "Whether to keep the access token in state. When false, state holds only its SHA-256, " +
					"and the `jellyfin_api_key` ephemeral resource reads the token when a configuration needs it, " +
					"for example to send it write-only to a secret store. Changing it keeps the key. Defaults to true.",
				MarkdownDescription: "Whether to keep the access token in state. When false, state holds only its SHA-256, " +
					"and the `jellyfin_api_key` ephemeral resource reads the token when a configuration needs it, " +
					"for example to send it write-only to a secret store. Changing it keeps the key. Defaults to `true`.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
		},
	}
}

// ModifyPlan plans id and access_token unknown when store_access_token
// changes, since the update stores the token or drops it.
func (r *APIKeyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state APIKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || plan.StoreToken.IsUnknown() || plan.storesToken() == state.storesToken() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), types.StringUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("access_token"), types.StringUnknown())...)
}

func (r *APIKeyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, "Resource", &resp.Diagnostics)
}

func (r *APIKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data APIKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Jellyfin does not return the new key, so Create diffs the listings before
	// and after; a concurrent Create would pollute that diff.
	apiKeyCreateMu.Lock()
	defer apiKeyCreateMu.Unlock()

	before, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list API keys before creation", err.Error())
		return
	}

	if err := r.client.CreateAPIKey(ctx, data.AppName.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to create API key", err.Error())
		return
	}

	after, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list API keys after creation", err.Error())
		return
	}

	newKey := createdAPIKey(before, after, data.AppName.ValueString())
	if newKey == nil {
		resp.Diagnostics.AddError("Failed to find created API key", "The newly created API key was not found in the server response.")
		return
	}

	appName := data.AppName
	data.setKey(*newKey)
	data.AppName = appName

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// apiKeyCreateMu serializes the creates of this provider, each of which finds
// the key it made by comparing the keys listed before and after.
var apiKeyCreateMu sync.Mutex

// createdAPIKey returns the key after lists and before does not: the one
// named appName, else the only new one, else nil.
func createdAPIKey(before, after []client.APIKey, appName string) *client.APIKey {
	existing := make(map[string]bool, len(before))
	for _, k := range before {
		existing[k.AccessToken] = true
	}
	var created []*client.APIKey
	for i := range after {
		if existing[after[i].AccessToken] {
			continue
		}
		if after[i].AppName == appName {
			return &after[i]
		}
		created = append(created, &after[i])
	}
	if len(created) == 1 {
		return created[0]
	}
	return nil
}

func (r *APIKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data APIKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	keys, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read API keys", err.Error())
		return
	}

	key := data.findKey(keys)
	if key == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	data.setKey(*key)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update changes only whether state keeps the token: app_name requires
// replacement.
func (r *APIKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state APIKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	keys, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read API keys", err.Error())
		return
	}
	key := state.findKey(keys)
	if key == nil {
		resp.Diagnostics.AddError("API key not found", "The API key in state no longer exists on the server. Refresh to plan a new one.")
		return
	}
	plan.setKey(*key)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *APIKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data APIKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	token := data.AccessToken.ValueString()
	if token == "" {
		keys, err := r.client.GetAPIKeys(ctx)
		if err != nil {
			resp.Diagnostics.AddError("Failed to read API keys", err.Error())
			return
		}
		key := data.findKey(keys)
		if key == nil {
			return
		}
		token = key.AccessToken
	}
	if err := r.client.DeleteAPIKey(ctx, token); err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete API key", err.Error())
	}
}

// ImportState takes the access token of the key, `sha256:` and the token's
// SHA-256, or, when no key has that token, its app name. Imported by its
// token, state keeps the token; imported any other way, state keeps only its
// SHA-256, as with store_access_token false, so the token reaches neither the
// import's plan nor state. A configuration that stores the token then plans
// an in-place update that reads it.
func (r *APIKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	keys, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list API keys", err.Error())
		return
	}

	key, problem := importedAPIKey(keys, req.ID)
	if key == nil {
		resp.Diagnostics.AddError("Failed to import API key", problem)
		return
	}

	data := APIKeyResourceModel{StoreToken: types.BoolValue(req.ID == key.AccessToken)}
	data.setKey(*key)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// importedAPIKey returns the key whose access token is id, the key whose
// token has the SHA-256 after a `sha256:` prefix, else the only key
// whose app name is id. Without one it returns nil and what is wrong, which
// never contains an access token.
func importedAPIKey(keys []client.APIKey, id string) (*client.APIKey, string) {
	if i := slices.IndexFunc(keys, func(k client.APIKey) bool { return k.AccessToken == id }); i >= 0 {
		return &keys[i], ""
	}
	if sum, ok := strings.CutPrefix(id, "sha256:"); ok {
		if i := slices.IndexFunc(keys, func(k client.APIKey) bool { return apiKeySHA256(k.AccessToken) == sum }); i >= 0 {
			return &keys[i], ""
		}
		return nil, fmt.Sprintf("No API key has an access token with the SHA-256 %s.", sum)
	}

	var named []*client.APIKey
	for i := range keys {
		if keys[i].AppName == id {
			named = append(named, &keys[i])
		}
	}
	switch len(named) {
	case 0:
		return nil, fmt.Sprintf("No API key has %q as its access token or app name.", id)
	case 1:
		return named[0], ""
	default:
		return nil, fmt.Sprintf("%d API keys have the app name %q. Import one of them by its access token.", len(named), id)
	}
}
