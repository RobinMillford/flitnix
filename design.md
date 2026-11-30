# Design: Flitnix

The locked system for the frontend. Every Hallmark run reads this first; the eight screens share it. Change it on purpose, here, not in a component.

## System
- Genre: modern-minimal
- Shape of the first page: app screen (eight typed tab panels in one shell)
- Theme: readable app (reconsidered away from editorial flatness; calm readable type, boxed shapes, restrained colour)
- Axes: light/neutral/chromatic-cool · posture: restrained
- Signature: the transfer ledger, hairline-ruled rows with tabular figures inside a boxed panel

## Tokens
`frontend/src/tokens.css` is the source of truth. Legacy `--bg-*`, `--text-*`, `--accent*` and `--border-*` names are contract aliases of these roles; components read them by name.

```css
:root {
  --color-paper: oklch(97% 0.007 86);   --color-paper-2: oklch(94% 0.010 86);
  --color-paper-3: oklch(91.5% 0.012 84);
  --color-ink: oklch(16% 0.012 280);    --color-ink-2: oklch(29% 0.011 280);
  --color-muted: oklch(48% 0.010 75);   --color-rule: oklch(85% 0.009 85);
  --color-rule-2: oklch(64% 0.010 80);
  --color-accent: oklch(49% 0.130 152); --color-accent-ink: oklch(98% 0.005 88);
  --color-focus: oklch(52% 0.135 152);
  --font-display: "IBM Plex Sans", ui-sans-serif, system-ui, sans-serif;
  --font-ui: "IBM Plex Sans", ui-sans-serif, system-ui, sans-serif;
  --font-body: "IBM Plex Sans", ui-sans-serif, system-ui, sans-serif;
  --radius-card: 8px; --radius-pill: 999px; --radius-sm: 6px; --radius-md: 8px;
  --rule-hair: 1px; --rule-heavy: 4px; --shadow-card: 0 1px 2px oklch(21% 0.028 262 / 0.06);
}
```
The spacing and type scales, easings and durations are the scaffold's and live in `tokens.css`. `:root[data-theme="dark"]` derives an ink night from the same family; it is not an inversion.

## Controls
- Primary: ink fill, `--radius-md`, 32 to 40px minimum; text in paper; hover steps one lightness.
- Secondary: hairline outline, same radius and height; ghost is a typographic action.
- Fields: paper ground, edge at a constant 1px, an `outline` focus ring, `--radius-md`.
- Accent is a signal only: selection, live state, focus, one tag, under 5%. Never a band or a field.

## Type
- One readable sans, **IBM Plex Sans**, everywhere: 400 body, 500 UI/labels, 600 heads, `--display-weight: 600`, no condensed width, no serif.
- Calm sizes: body 16px, UI 14px, labels 13px, heads not tracked.
- No mono, no tracked capitals, no em dash in copy, no arrow glued to a button label.

## Shapes
- Boxed outer panels: `1px` rule + paper ground + `--radius-md` + `--shadow-card`; inner rows flat + hairline; no card inside a card.

## Motion
- Character: still. State changes at `--dur-micro`; progress uses `transform: scaleX`, not width.
- One phone frame is kept (waive 47b); the on-demand video preview has no poster (waive 28b).
- Under reduced motion everything ends at once.

## Exports
`frontend/src/tokens.css` and `frontend/src/base.css` in this project. Tailwind, DTCG or shadcn blocks are added here on request.
