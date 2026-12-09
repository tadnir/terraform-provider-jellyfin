// Copyright IBM Corp. 2021, 2025
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/ThePhaseless/terraform-provider-jellyfin/internal/client"
)

var _ ephemeral.EphemeralResourceWithConfigure = &APIKeyEphemeralResource{}

// NewAPIKeyEphemeralResource creates a new API key ephemeral resource.
func NewAPIKeyEphemeralResource() ephemeral.EphemeralResource {
	return &APIKeyEphemeralResource{}
}

// APIKeyEphemeralResource reads the access token of an existing API key
// without storing it in plan or state.
type APIKeyEphemeralResource struct {
	client *client.Client
}

// APIKeyEphemeralResourceModel describes the ephemeral resource data model.
type APIKeyEphemeralResourceModel struct {
	AppName     types.String `tfsdk:"app_name"`
	TokenSHA256 types.String `tfsdk:"access_token_sha256"`
	AccessToken types.String `tfsdk:"access_token"`
}

func (r *APIKeyEphemeralResource) Metadata(_ context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_key"
}

func (r *APIKeyEphemeralResource) Schema(_ context.Context, _ ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	const desc = "Reads the access token of an existing API key, never stored in plan or state, " +
		"for example to send it write-only to a secret store. Pair it with a `jellyfin_api_key` resource " +
		"whose `store_access_token` is false. Requires Terraform 1.10 or later."
	resp.Schema = schema.Schema{
		Description:         desc,
		MarkdownDescription: desc,
		Attributes: map[string]schema.Attribute{
			"access_token_sha256": schema.StringAttribute{
				Description:         "The hex SHA-256 of the key's access token, as the `jellyfin_api_key` resource exports it.",
				MarkdownDescription: "The hex SHA-256 of the key's access token, as the `jellyfin_api_key` resource exports it.",
				Optional:            true,
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(path.MatchRoot("access_token_sha256"), path.MatchRoot("app_name")),
				},
			},
			"app_name": schema.StringAttribute{
				Description:         "The app name of the key, which exactly one key must have.",
				MarkdownDescription: "The app name of the key, which exactly one key must have.",
				Optional:            true,
				Computed:            true,
			},
			"access_token": schema.StringAttribute{
				Description:         "The access token of the key.",
				MarkdownDescription: "The access token of the key.",
				Computed:            true,
				Sensitive:           true,
			},
		},
	}
}

func (r *APIKeyEphemeralResource) Configure(_ context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	r.client = configuredClient(req.ProviderData, "Ephemeral Resource", &resp.Diagnostics)
}

func (r *APIKeyEphemeralResource) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var data APIKeyEphemeralResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	keys, err := r.client.GetAPIKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read API keys", err.Error())
		return
	}
	key, problem := ephemeralAPIKey(keys, data.TokenSHA256.ValueString(), data.AppName.ValueString())
	if key == nil {
		resp.Diagnostics.AddError("API key not found", problem)
		return
	}
	data.AppName = types.StringValue(key.AppName)
	data.TokenSHA256 = types.StringValue(apiKeySHA256(key.AccessToken))
	data.AccessToken = types.StringValue(key.AccessToken)
	resp.Diagnostics.Append(resp.Result.Set(ctx, &data)...)
}

// ephemeralAPIKey returns the key whose token has the SHA-256 sum or, without
// one, the only key named appName. Without one it returns nil and what is
// wrong, which never contains an access token.
func ephemeralAPIKey(keys []client.APIKey, sum, appName string) (*client.APIKey, string) {
	var found []*client.APIKey
	for i := range keys {
		if sum != "" && apiKeySHA256(keys[i].AccessToken) == sum || sum == "" && keys[i].AppName == appName {
			found = append(found, &keys[i])
		}
	}
	switch {
	case len(found) == 1:
		return found[0], ""
	case sum != "":
		return nil, fmt.Sprintf("No API key has an access token with the SHA-256 %s.", sum)
	case len(found) == 0:
		return nil, fmt.Sprintf("No API key has the app name %q.", appName)
	default:
		return nil, fmt.Sprintf("%d API keys have the app name %q. Use access_token_sha256 instead.", len(found), appName)
	}
}
