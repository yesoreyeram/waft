# `auth`

> **Status: planned, not implemented yet.** Layer 2 (Data access and processing). Tracked in [#23](https://github.com/yesoreyeram/waft/issues/23). This placeholder is replaced by the module's own README when it is implemented.

Apply credentials to requests.

## Scope

- Credential types using the Nango auth vocabulary: API key (header or query), bearer, basic, OAuth2 client credentials, OAuth2 refresh token
- Auth entries as alternatives (OR) and combined credentials (AND), as the manifest declares
- Token cache with refresh before expiry, de-duplicated concurrent refreshes
- Credentials resolved through `secrets`; tokens never logged

## Facts

- **Module path:** `github.com/yesoreyeram/waft/auth`
- **Depends on:** `faults`, `secrets`, `golang.org/x/oauth2`
- **License:** Apache-2.0
