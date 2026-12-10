# An API key is imported by its app name, by the SHA-256 of its access token,
# or by its access token when several keys share the app name. Imported by
# app name or SHA-256, state keeps only the token's SHA-256.
terraform import jellyfin_api_key.example "my-application"
terraform import jellyfin_api_key.example "sha256:<hex sha-256 of the access token>"
terraform import jellyfin_api_key.example <access-token>
