# `docs`

Project documentation that is not tied to a single module. Each module documents itself in its own `README.md` and godoc.

## Contents

- [`adr/`](adr): Architecture Decision Records, one per significant decision.
- [`ui/`](ui): web UI design-system plans and route specs.

## Planned ([#11](https://github.com/yesoreyeram/waft/issues/11))

- Architecture overview and layer diagram
- Threat model: credential brokering, SSRF, data exfiltration and agent misuse. It is reviewed before layer 1 is tagged.
- Observability conventions: log fields, span names and metrics, matching [`obs`](../obs)
- Operations runbooks for the server: deploy, upgrade, backup and incident response

## License

Apache-2.0.
