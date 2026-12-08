# Workflow list (`/workflows`)

## Purpose

List workflows with deterministic mock-backed data so operators can scan status and open run detail.

## Composition

Use only `@waft/ui` and `@waft/patterns`:

- `@waft/patterns/PageShell` as route container
- `@waft/patterns/FilterBar` for search and status filters
- `@waft/patterns/DataTable` for workflow rows and sortable columns
- `@waft/patterns/EmptyState` and `@waft/patterns/ErrorState`

## Data contract (release 1)

- Route consumes a typed mock client interface shared with the future OpenAPI-backed client
- Fixture data is deterministic and checked into the web workspace test fixtures

## States and checks

- Loading table
- Empty results after filtering
- Request error and recovery action
- Ready table with sorting and keyboard navigation
- 100k-row fixture check keeps rendered rows bounded while scrolling

## Accessibility

- Table headers and row actions are keyboard reachable
- Sort state is announced with accessible labels
- Focus remains visible in both themes

## Evidence

- Storybook stories for loading/empty/error/ready in both themes
- Playwright: `web/apps/web/e2e/workflow-list.spec.ts`
