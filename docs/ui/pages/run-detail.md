# Run detail (`/runs/:runId`)

## Purpose

Show one workflow run with step status and a streaming update panel using the typed mock API client in release 1.

## Composition

Use only `@waft/ui` and `@waft/patterns`:

- `@waft/patterns/PageShell` for route container
- `@waft/patterns/RunStatus` for summary and lifecycle state
- `@waft/patterns/DataTable` for step/event rows
- `@waft/patterns/ErrorState` for request or stream failures

## Data contract (release 1)

- Route consumes the shared app-facing client interface used by mock and future OpenAPI-backed clients
- Streaming fixture delivers deterministic updates and a deterministic end-of-stream event

## States and checks

- Loading run summary
- Request error and recovery action
- Stream connected with incremental updates
- Stream end state
- Stream disconnect handling and reconnect action
- Route exit cancels active stream subscription

## Accessibility

- Timeline and step rows are keyboard reachable
- Stream connection status is exposed in text, not color alone
- Focus remains visible in both themes

## Evidence

- Storybook stories for non-streaming states in both themes
- Playwright: `web/apps/web/e2e/run-detail.spec.ts`
