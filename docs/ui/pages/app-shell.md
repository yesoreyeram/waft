# App shell (`/`)

## Purpose

The app shell establishes global navigation, theme and density controls, and a stable layout container for every route in release 1.

## Composition

Use only `@waft/ui` and `@waft/patterns`:

- `@waft/patterns/PageShell` for header, navigation and content slot
- `@waft/ui` controls for theme and density toggles
- `@waft/ui` status surface for global API connection state

## States

- Loading: shell chrome visible while route content loads
- Error: global non-blocking banner when shell-level data fetch fails
- Ready: nav + current route content

## Accessibility

- Keyboard users can move through global nav, theme toggle and density toggle in a predictable order
- Visible focus is present in light and dark themes
- Landmarks include header, navigation and main content

## Evidence

- Storybook stories for shell states in both themes
- Playwright: `web/apps/web/e2e/app-shell.spec.ts`
