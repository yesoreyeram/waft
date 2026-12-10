# Waft

Waft is an open-source, headless engine for **governed query and act**:

- **Runtime connectors** described by declarative manifests, drafted from discovery (OpenAPI, GraphQL, SQL schemas, well-known endpoints) instead of hand-written plugins.
- **Workflows** that call, join, filter and transform results across sources, in the style of n8n or Postman Flows.
- **Actions** behind approvals, with a complete audit trail.

Grafana is the first and best client. Waft also serves agents (MCP), a CLI and an HTTP API.

> Status: early development. The roadmap is tracked in [issue #2](https://github.com/yesoreyeram/waft/issues/2).

## Repository layout

Waft is a Go workspace (`go.work`, Go 1.27) with **one module per library**. Modules are versioned and tagged independently, for example `frame/v0.1.0`.

Modules are arranged in layers. A module may import only modules in lower layers (and a submodule its parent). The layer of every module is declared in [`layers.json`](layers.json) and enforced in CI by [`tools/layercheck`](tools/layercheck).

| Layer | Modules |
| --- | --- |
| 0 Foundation | `frame`, `faults`, `obs`, `redact`, `config`, `testkit` |
| 1 Platform services | `secrets`, `netguard`, `resilience`, `audit` |
| 2 Data access and processing | `httpx`, `auth`, `paginate`, `extract` (+ `jq`, `jsonata`, `xml`), `transform`, `join`, `sqlsource`, `frame/arrow`, `manifest` |
| 3 Connector runtime | `discover`, `connector` (+ `sql` and its drivers), `registry` |
| 4 Workflow engine | `workflow`, `engine`, `nodes`, `policy`, `actions`, `semantic` |
| 5 State and interfaces | `store`, `api`, `mcp`, `sdk-go`, `cli`, `server`, `clients/grafana` |

### End state

Every folder has a `README.md` (except `.github`, which uses `index.md` so GitHub keeps the root README as the homepage). A folder whose module is not built yet holds a short placeholder README with its purpose, scope, dependencies and tracking issue. The module's own README replaces it when the module lands. ✅ marks merged modules.

```text
waft/
├── .github/            CI, issue and PR templates, Dependabot
├── docs/               architecture, threat model, runbooks
│   └── adr/            architecture decision records
├── licenses/           Apache-2.0 and AGPL-3.0 texts
├── scripts/            check.sh, modules.sh
├── spec/               language-neutral formats
│   ├── frame/          frame JSON wire format
│   ├── manifest/       connector manifest schema
│   └── workflow/       workflow schema and node catalogue
├── tools/
│   └── layercheck/     ✅ enforces layers.json
│
│   Layer 0: Foundation
├── frame/              ✅ tabular data with nullable types and status
│   └── arrow/          (layer 2) Apache Arrow conversion
├── faults/             ✅ shared error model
├── obs/                ✅ logs, traces and metrics
├── redact/             secrets and PII removal
├── config/             ✅ typed configuration
├── testkit/            ✅ shared test helpers
│
│   Layer 1: Platform services
├── secrets/            secret references, never values
│   └── vault/          HashiCorp Vault backend
├── netguard/           ✅ outbound network safety (SSRF)
├── resilience/         retry, breaker, rate limit, bulkhead
├── audit/              tamper-evident audit trail
│
│   Layer 2: Data access and processing
├── httpx/              safe, observable HTTP client
├── auth/               apply credentials to requests
├── paginate/           safe pagination
├── extract/            ✅ payloads to frames
│   ├── jq/             jq extractor
│   ├── jsonata/        JSONata extractor
│   └── xml/            XPath and CSS selectors
├── transform/          ✅ pure operations on frames
├── join/               cross-source joins
├── sqlsource/          read-only SQL into frames
├── manifest/           connector manifest in Go
│
│   Layer 3: Connector runtime
├── discover/           draft manifests from specs
├── connector/          run a manifest operation into frames
│   └── sql/            SQL connections from manifests (ADR 0002)
├── registry/           versioned, signed manifests
│
│   Layer 4: Workflow engine
├── workflow/           workflow definitions
├── engine/             execute plans
├── nodes/              standard node library
├── policy/             authorization and data policy
├── actions/            safe writes with approvals
├── semantic/           shared meaning across sources
│
│   Layer 5: State and interfaces
├── store/              persistence interfaces
│   ├── sqlite/         SQLite backend
│   └── postgres/       PostgreSQL backend
├── api/                HTTP/JSON API
├── mcp/                MCP server for agents
├── sdk-go/             typed Go client (Apache-2.0)
├── cli/                the waft command
├── server/             the deployable server
└── clients/
    └── grafana/        Grafana data source plugin
```

## Development

The toolchain (Go and the lint tools, at pinned versions) and the common tasks are defined in [`mise.toml`](mise.toml):

```sh
mise install                  # Go 1.27.4, staticcheck, govulncheck
mise run check                # lint, tests with -race, govulncheck: what a PR must pass
mise run lint                 # fmt, vet, staticcheck, tidy, layers
mise run fuzz redact 60s      # every fuzz target of one module
mise run work:sync            # regenerate go.work after adding a module
mise tasks                    # list every task
```

The tasks wrap [`scripts/`](scripts), which CI runs too, so the scripts also work without mise:

```sh
scripts/check.sh all          # gofmt, vet, layer check, tests with -race
scripts/check.sh staticcheck  # needs staticcheck on PATH
scripts/check.sh vuln         # needs govulncheck on PATH
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the design principles every change follows, and [docs/adr](docs/adr) for recorded decisions.

## License

The specifications, layer 0 to 2 libraries and `sdk-go` are licensed under [Apache-2.0](licenses/Apache-2.0.txt). The engine, server and other layer 3 to 5 modules are licensed under [AGPL-3.0](licenses/AGPL-3.0.txt). Each module states its license in its own `LICENSE` file; see [ADR 0001](docs/adr/0001-workspace-modules-and-layers.md).
