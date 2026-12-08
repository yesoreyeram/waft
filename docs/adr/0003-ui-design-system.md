# ADR 0003: Web UI and design system

- Status: proposed
- Date: 2026-12-08

## Context

Waft will get its own web interface: workflow editing, run and approval views, data previews, and an admin surface. Until now the only UI is the Grafana plugin's query editor (#49), which Grafana styles. The web app needs a design system so that every page shares one set of tokens, primitives and components, and so that the design is documented and tested in isolation.

Constraints:

- Light and dark themes are both first-class. Neither is a later addition.
- The interface is data-dense. Operators scan tables and frames, so the default density is compact, and comfortable spacing is an option, not the default.
- Components must work with server-rendered and client-rendered React, and with streaming responses from Waft's API (`api`, #44) and MCP (`mcp`, #45).
- Accessibility is a requirement, not a polish step: WCAG 2.2 AA contrast, keyboard operation and visible focus everywhere.
- Charts, tables and graphs come later, but the token and layout rules must already accommodate them.

## Decision

1. **Location.** The UI lives under `web/` in the same repository, as a pnpm workspace separate from the Go workspace. The Go layer rule (ADR 0001) does not apply to it. A web package may depend only on packages in a lower tier of the table below, and CI enforces this with a dependency check.

   | Tier | Package | Contents |
   | --- | --- | --- |
   | 0 | `@waft/tokens` | Design tokens as data, generated CSS variables, theme maps |
   | 1 | `@waft/ui` | Primitives and components (shadcn-based), no data fetching |
   | 2 | `@waft/patterns` | Compositions: data table shell, filter bar, run status, approval card |
   | 3 | `apps/web` | Routes, data fetching, state, the `api` client |

2. **Stack.**
   - **React** (current stable) with **TypeScript** in strict mode.
   - **shadcn/ui** as the source of component code. Components are copied into `@waft/ui` and owned by us; we do not depend on the shadcn package at runtime. Radix primitives come in through shadcn.
   - **Tailwind CSS v4**, with the tokens exposed as Tailwind theme variables. No other styling system.
   - **Vercel UI SDK** (`@ui-sdk/core` and `@ui-sdk/react`) for the headless interaction behaviour: keyboard navigation, focus management, selection, dismissal, popups, drag and drop, and the ARIA they need. It ships behaviour, not styled components, so shadcn supplies the look. Radix already provides most of the same behaviour for the components shadcn wraps, so the UI SDK's added value is not yet shown. It is adopted because the project asked for it, and phase 2 must demonstrate the gain against the Radix baseline before the dependency is kept. It is used only in `@waft/ui`; `@waft/patterns` and `apps/web` use our primitives, never the UI SDK directly. It is in beta (`0.1.0-beta.1`, Apache-2.0), so versions are pinned exactly and upgrades go through their own pull request.
   - It is not the Vercel AI SDK. Streaming output from agents and workflows is handled by the `api` client, and no AI-specific package is part of the design system.
   - **Storybook** for every `@waft/ui` and `@waft/patterns` component, with the theme switcher as a toolbar control.
   - **Vitest** for unit tests and **Playwright** for end-to-end tests and screenshots.

3. **Tokens.** Tokens are the only source of colour, spacing, type, radius, elevation and motion values. Components never use a raw value.
   - Tokens are stored as JSON in `web/packages/tokens/src/`, grouped as `core` (raw scales), `semantic` (intent: `surface`, `text`, `border`, `accent`, `danger`, `success`, `warning`) and `component` (only where a component needs its own value).
   - A build step emits CSS custom properties. Themes are attributes on the root: `data-theme="dark"` and `data-theme="light"`. Dark is the default when the OS prefers it; the user's choice is stored and wins.
   - Semantic tokens change value per theme; components reference semantic tokens only. A lint rule rejects hex colours, raw `px` spacing and arbitrary Tailwind values outside `@waft/tokens`.

4. **Density and scale.**
   - Base font 13px body, 12px for dense tables and metadata, 4px spacing grid, 6px and 8px control radii.
   - Control heights: 24px compact (default), 28px standard, 32px comfortable. Density is a token set selected by a root attribute, not a per-component prop.

5. **Primitives and components.** Primitives are the shadcn-based set (button, input, select, checkbox, switch, tabs, dialog, popover, tooltip, menu, toast, badge, card, separator, skeleton). Each has:
   - a documented API with no more than the variants the design rules allow;
   - a Storybook story per state (default, hover, focus, disabled, error, loading) in both themes;
   - an accessibility test (axe) and keyboard tests;
   - a visual regression snapshot.

6. **Design rules.** Written in `docs/ui/design-principles.md` and enforced in review. The rules are: one primary action per view; status is shown by colour and an icon or label, never colour alone; destructive actions require confirmation and a reason where audit applies; empty, loading and error states are part of every component; numbers are right-aligned, tabular and use the same formatting everywhere; time is shown in the user's zone, with the absolute time available on hover.

7. **Pages.** A page is composed only from `@waft/patterns` and `@waft/ui`. Page specs in `docs/ui/pages/` describe the layout, states and data for each route before implementation.

8. **Future components.** Tables, charts (line, bar, pie) and graph views are added as `@waft/patterns` components on top of `frame` data. Charts use one palette from the tokens, meet contrast rules in both themes, and always expose the underlying data as a table.

9. **Review and evidence.**
   - Every UI pull request includes screenshots of each changed component or page in both themes at desktop width, produced by Storybook or Playwright. Pull requests that change no visible output say so instead.
   - Screenshots are captured at device scale factor 2 and stored as PR description images, not committed to the repository.
   - Storybook is published from CI for each merged change to `main`.

10. **Licence.** `web/` uses Apache-2.0, matching the SDK and specification packages, so that embedders and plugins can reuse the components. The `apps/web` application is AGPL-3.0, consistent with the server it talks to.

## Alternatives considered

- **shadcn and Radix alone, without the UI SDK.** Radix already supplies keyboard navigation, focus management and ARIA for the composite primitives shadcn wraps (select, tabs, dialog, menu, popover), and it is stable. This is the simpler option and the default if the UI SDK's benefit is not shown in phase 2. Keeping this option open is why the UI SDK is pinned and confined to `@waft/ui`.
- **Waiting for a stable UI SDK release before starting.** Phase 1 (tokens) does not depend on it, so the decision can be revisited before phase 2 without blocking foundations.
- **A component library such as Mantine or MUI.** Faster to start, but its theming and density model would fight the token rules above, and we would not own the code.
- **Using the Grafana plugin UI kit for the web app.** It ties the product to Grafana's design and to its plugin runtime.
- **Putting the UI in its own repository.** It would separate the UI from the API changes it depends on; the monorepo keeps them in one review.

## Consequences

- Visual consistency and accessibility are checked by tooling (lint, axe, snapshots), not only by review.
- Every component carries three artefacts (story, test, token usage), so adding one costs more up front.
- The UI SDK is beta. Pinned versions and a Storybook and Playwright run on every upgrade limit the risk. If it stalls or changes its API, its behaviour can be replaced by Radix primitives, which shadcn already builds on, without changing the public component APIs.
- CI gains a `web` job (install, lint, typecheck, test, Storybook build, Playwright smoke) and a layer check for `web/`.
- The design principles and page specs are living documents; changing a principle needs a new ADR that supersedes this one.
