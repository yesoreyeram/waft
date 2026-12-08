# Web interface delivery plan

Decisions: [ADR 0003](../adr/0003-ui-design-system.md). Each phase is a set of pull requests; each pull request has screenshots in its description where it changes visible output.

## Epic sign-off target (#66)

Release 1 closes the epic when these are complete:

- Design-system phases 1 to 4 (`#67` to `#70`) plus phase 5 routes for app shell, workflow list and run detail.
- Storybook publish from `main` by CI, with at least one linked successful publish run.
- Every implemented route listed in `docs/ui/pages/` is composed from `@waft/patterns` and `@waft/ui`.
- Live API integration stays out of scope for this epic and is tracked separately after `#44` publishes its contract.

Release 1 excludes workflow editing, dedicated approval views, data previews and admin routes.

### Release 1 route inventory

| Route | Page spec | Playwright coverage | Status |
| --- | --- | --- | --- |
| `/` (app shell landing) | [`pages/app-shell.md`](pages/app-shell.md) | `web/apps/web/e2e/app-shell.spec.ts` | planned |
| `/workflows` | [`pages/workflow-list.md`](pages/workflow-list.md) | `web/apps/web/e2e/workflow-list.spec.ts` | planned |
| `/runs/:runId` | [`pages/run-detail.md`](pages/run-detail.md) | `web/apps/web/e2e/run-detail.spec.ts` | planned |

## Phase 0: foundations (this ADR)

- ADR 0003 accepted; `docs/ui/` created with this plan.
- Pick the exact versions of React, Tailwind, Storybook, Playwright and `@ui-sdk/react` / `@ui-sdk/core` (beta, pinned), and record them in `web/README.md`.

## Phase 1: tokens and theme

- `@waft/tokens`: core, semantic and density tokens; CSS build; dark and light maps.
- Lint rule forbidding raw colour, spacing and arbitrary Tailwind values outside tokens.
- Storybook with the theme and density toolbar; a token page that shows every token in both themes.
- `design-principles.md` written and linked from the README.
- Screenshots: the token page in both themes.

## Phase 2: primitives

- `@waft/ui`: button, input, select, checkbox, switch, tabs, dialog, popover, tooltip, menu, toast, badge, card, separator, skeleton. Styling from shadcn; keyboard and focus behaviour from `@ui-sdk/react` for the composite components (select, menu, tabs, popover, dialog).
- Each with stories (all states, both themes), axe tests, keyboard tests, visual snapshots.
- Screenshots: each primitive's story grid in both themes.
- Storybook publish is configured in CI and runs on every merge to `main`.

## Phase 3: patterns and data display

- `@waft/patterns`: page shell, filter bar, empty and error states, run status, approval card.
- Data table (sorting, column visibility, row selection, virtualised rows for large frames).
- The table keeps rendered rows bounded while scrolling a fixed 100k-row fixture, verified by Playwright.
- A reproducible browser and runner are recorded for a scroll/sort latency budget check, and that budget is asserted in Playwright.
- Screenshots: table at 1k and 100k rows; filter bar in each state.

## Phase 4: charts and graphs

- Line, bar and pie charts on the same palette, with a data-table fallback and keyboard navigation.
- Graph view for workflow and lineage diagrams.
- Keyboard acceptance verifies users can reach and inspect graph nodes and connections with visible focus in both themes.
- Screenshots: each chart in both themes, plus its table fallback.

## Phase 5: application

- `apps/web` shell, routing, the `api` client (#44) and streaming panels fed by the `api` client's streams.
- Page specs in `docs/ui/pages/` before each page is built.
- Playwright end-to-end tests with screenshots attached to the pull request.
- Release-1 routes use deterministic fixtures for workflow list and run detail.
- Route tests cover loading, empty results where applicable, request error with recovery, and a run stream that delivers updates then ends.
- Playwright exercises a stream disconnect and verifies leaving the route cancels the subscription.
- The mock client and later OpenAPI-backed client share the same app-facing interface so route tests are reused in the `#44` handoff.

## Issues to open

The web UI is its own epic, [#66](https://github.com/yesoreyeram/waft/issues/66), under the roadmap (#2), with one sub-issue per phase. It does not wait for the Go layers: phase 5 uses a typed mock until the API contract from #44 is published. The web phases are not Go modules, so they use the web definition of done below instead of the Go one in [`CONTRIBUTING.md`](../../CONTRIBUTING.md).

## Web definition of done

Every web change (package or page) is complete when:

- [ ] TypeScript strict, no `any` outside generated code; `pnpm typecheck` passes
- [ ] ESLint and the token lint rule pass; no raw colour, spacing or arbitrary Tailwind value outside `@waft/tokens`
- [ ] Each component has a Storybook story per state (default, hover, focus, disabled, error, loading) in both themes
- [ ] Vitest unit tests; axe accessibility test; keyboard interaction test for interactive components
- [ ] Visual snapshot for each story; screenshots in the PR description in both themes
- [ ] Dependency tier check passes (ADR 0003 decision 1)
- [ ] Storybook build and Playwright smoke test pass in CI
- [ ] README or Storybook docs page updated; design rules followed (`docs/ui/design-principles.md`)
- [ ] PR includes desktop screenshots in both themes for visible changes, or states that there is no visible output change
