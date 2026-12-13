# `docs/adr`

Architecture Decision Records. Each file records one decision: its context, the options considered, the choice and its consequences.

## Rules

- Copy [`0000-template.md`](0000-template.md) to the next free number, `NNNN-short-title.md`.
- A record starts as `proposed` and becomes `accepted` when its pull request merges.
- Accepted records are never rewritten. To change a decision, write a new record that supersedes the old one, and mark the old one `superseded by ADR NNNN`.
- Any new third-party dependency in a module, or any change to the layer rules, needs an ADR.

## Index

- [0001](0001-workspace-modules-and-layers.md): Go workspace, one module per library, layers and licensing.
- [0002](0002-sql-connectors.md): SQL connectors: `connector/sql`, named queries, secrets, `netguard` dialing and driver modules.
- [0003](0003-ui-design-system.md): Web UI and design system: tokens, shadcn, Vercel UI SDK (beta) for interaction behaviour, Storybook, dark and light themes.
- [0004](0004-jsonata-library.md): JSONata library for `extract/jsonata`: blues/jsonata-go v1.5.4, evaluations serialized, time limit by abandonment.
