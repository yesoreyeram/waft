# Web interface delivery plan

Decisions: [ADR 0003](../adr/0003-ui-design-system.md). Each phase is a set of pull requests; each pull request has screenshots in its description where it changes visible output.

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

## Phase 3: patterns and data display

- `@waft/patterns`: page shell, filter bar, empty and error states, run status, approval card.
- Data table (sorting, column visibility, row selection, virtualised rows for large frames).
- Screenshots: table at 1k and 100k rows; filter bar in each state.

## Phase 4: charts and graphs

- Line, bar and pie charts on the same palette, with a data-table fallback and keyboard navigation.
- Graph view for workflow and lineage diagrams.
- Screenshots: each chart in both themes, plus its table fallback.

## Phase 5: application

- `apps/web` shell, routing, the `api` client (#44) and streaming panels fed by the `api` client's streams.
- Page specs in `docs/ui/pages/` before each page is built.
- Playwright end-to-end tests with screenshots attached to the pull request.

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
