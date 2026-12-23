# Design: the dashboard's visual style

> The source of truth for how the dashboard looks: colour, type, shape, depth, motion, and the shared parts every screen is built from. `WEB_UI.md` owns the stack. `DASHBOARD.md` owns what is on each screen and what it does. This doc replaces the Oatmeal / olive style (`DECISIONS.md` 2026-07-01).

## Status and scope

The style comes from the designer's prototype of two screens, Home and the Store. It is moved into the app in steps, on one branch. This is a **restyle**: what the screens do stays the same, except where this doc says otherwise.

**In scope now:** tokens and fonts, the shared parts, the wallpaper and the top bar, Home, the Store, then every other screen (app page, install steps, Files, Settings, login, first setup).

**Taken from the prototype as a look, for the matching thing we already have:** the notifications pop-up, the profile drop-down, the right-click menu, the folder pop-up.

**Not copied:** the prototype's settings window, its lock screen, its app windows, and its wallpaper, animation and grid controls. Our Settings stay as pages.

**Later, as features of their own:** folders on Home, drag and drop, more than one Home page, global search, dark mode.

## Principles

- **The apps carry the colour.** Our own controls are black, white, and see-through white. Colour comes from the wallpaper, app icons, covers, category icons and status.
- **Soft shapes, few lines.** Prefer a filled shape to a border. Use a thin line only to split rows or to edge a white icon on a white ground.
- **One token, one meaning.** Screens use the named tokens below, never a raw hex value or a Tailwind palette colour such as `amber-50`. Colours that are data (a category's colour, an app's accent, a person's avatar colour) are the exception.
- **Readable first.** Text meets a contrast of 4.5:1 on the ground it sits on. The prototype's 50% black does not (about 3.8:1), so secondary text is 60% black.

## Tokens

All tokens live in the `@theme` block of `web-ui/src/style.css`. The existing names stay, with new values, so screens recolour from one file.

### Colour

| Token | Value | Use |
|---|---|---|
| `background` | `#f1ebe7` | page ground (everywhere but Home) |
| `foreground` | `#000000` | text |
| `card`, `card-foreground` | `#ffffff`, `#000000` | cards, chips, fields |
| `panel` | `#fbf8f6` | dialogs |
| `muted` | `#0000000d` | hover and quiet fills |
| `tag` | `#0000001a` | small tags |
| `muted-foreground` | `#00000099` | secondary text |
| `border` | `#0000001a` | thin lines |
| `accent`, `accent-foreground` | `#000000`, `#ffffff` | main button, selected chip |
| `accent-hover` | `#262626` | main button hover |
| `link` | `#1f5cc4` | text links |
| `selection` | `#2f6fe4` | focus ring, selected choice, selected row |
| `glass`, `glass-hover`, `glass-strong` | `#ffffff80`, `#ffffffb3`, `#ffffffd9` | floating controls, their hover, pop-ups |
| `destructive`, `warning`, `info`, `success` | `#b3261e`, `#855000`, `#1a5fa8`, `#1d6b37` | status (red, amber, blue, green), always with words or an icon |
| `badge` | `#1f7a3d` | unread count, with white text |
| `wall-1` to `wall-4` | `#b88fa3` `#f3c3a3` `#c6cbe6` `#f4e7d2` | wallpaper |

Measured contrast of the text colours (WCAG, to 1). "Own tint" is the colour at 10% over `background`, the darkest ground the app puts it on.

| Text | on `background` | on `card` | on own tint |
|---|---|---|---|
| `foreground` | 17.8 | 21.0 | |
| `muted-foreground` | 5.5 | 5.7 | |
| `link` | 5.3 | 6.2 | 4.6 |
| `destructive` | 5.5 | 6.5 | 4.7 |
| `warning` | 5.7 | 6.7 | 4.9 |
| `info` | 5.5 | 6.5 | 4.8 |
| `success` | 5.5 | 6.5 | 4.8 |

White text reaches 21.0 on `accent`, 15.1 on `accent-hover` and 5.4 on `badge`. `selection` is for rings, borders and marks, not for small text on `background` (3.9). `muted-foreground` reaches only 3.8 on the darkest wallpaper colour, so text on the wallpaper uses `foreground`.

`muted`, `tag`, `border` and `muted-foreground` are see-through black, so they work on beige, on white and on glass. Do not use them where something must cover what is under it.

### Type

- **Google Sans** (`font-sans`) for everything: 400 body, 500 labels and buttons, 700 headings and names.
- **Geom** (`font-display`) 700, for the Store banner title and the moose wordmark only.
- Both are under the SIL Open Font License. They are bundled, never loaded from a CDN, because a box may be offline.

| Role | Size / line | Weight |
|---|---|---|
| Page title | 32 / 40 | 500 |
| Dialog title | 22 / 28 | 700 |
| Section title | 18 / 23 | 700 |
| App name, button, chip | 16 / 20 | 500 or 700 |
| Body, field | 15 or 16 / 22 | 400 |
| Secondary, tag | 13 / 16 | 500 |

### Shape, depth, motion

- **Corners** override Tailwind's own scale: `md` 10px, `lg` 12px, `xl` 16px (covers, cards), `2xl` 20px, `3xl` 28px (pop-ups), `4xl` 32px (banners, dialogs). Buttons, chips and the top bar controls are fully rounded. An app icon's corner is 26.19% of its width, at every size.
- **Heights:** top bar controls and chips 48px, large buttons 43px, small buttons 30px, fields 44px.
- **Shadows:** `shadow-pop` (`0 30px 80px -20px #0000004d`) for pop-ups, `shadow-dialog` (`0 40px 100px -20px #00000059`) for dialogs, `shadow-tile` (`0 2px 6px #0000000f, 0 16px 32px -12px #00000040`) for a hovered icon. Cards at rest have none.
- **Motion:** `ease-spring` (`cubic-bezier(.34, 1.36, .5, 1)`) for press and hover on icons and round controls, `ease-soft` (`cubic-bezier(.16, 1, .3, 1)`) for everything that opens. 120ms for menus, 240ms for pop-ups, 400ms for pages. With reduced motion set, nothing moves, the wallpaper included.

## Shared parts

They live in `web-ui/src/components/ui/`. A screen uses these and does not restyle its own copy: Button, IconButton, Heading, Field (label, hint, error), Input, Select, Textarea, Switch, Checkbox, Chip, Tag, Card, Dialog (and ConfirmDialog on top of it), Menu, Notice (info, warning, error, success), AppIcon, Spinner.

**AppIcon** draws an app's icon in the rounded square at any size. Today's catalog icons are not full-bleed, so the default is the icon centred on white.

## Layout

- **There is no dock.** The top bar is the whole navigation, fixed over the page: on the left one pill, App Store on Home and Home everywhere else; on the right the notifications bell, live resources, and the avatar. The avatar drop-down holds Files and Settings.
- **The middle of the top bar** is the search field in the Store. It is empty on every other page until global search exists.
- **Home** shows the wallpaper. Every other page has the plain `background`.
- **Width:** content is at most 1248px wide, with 24px at the sides, 16px on a phone.
- **Phones:** the left pill shrinks to its icon.

## Dark mode

Planned, not built. Screens use only tokens, so it arrives as a second set of values under a `.dark` class. Starting values from the prototype: `background` `#121214`, `foreground` `#f2f2f7`, `muted-foreground` `#ffffff8c`, `card` `#29292d`, `panel` `#1f1f23`, `tag` `#ffffff1f`, `border` `#ffffff1a`, `glass` `#1c1c1e73`, and a white main button with black text.
