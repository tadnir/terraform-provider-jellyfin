# Keep the token out of state: the resource stores only its SHA-256, and the
# ephemeral resource reads the token when a write-only argument needs it.
resource "jellyfin_api_key" "media_manager" {
  app_name           = "media-manager"
  store_access_token = false
}

ephemeral "jellyfin_api_key" "media_manager" {
  access_token_sha256 = jellyfin_api_key.media_manager.access_token_sha256
}

# For example, send it to an application's provider or a secret store through
# a write-only argument:
#   api_key_wo         = ephemeral.jellyfin_api_key.media_manager.access_token
#   api_key_wo_version = 1
