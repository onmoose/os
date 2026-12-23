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
| `badge` | `color(display-p3 0.3203 0.6724 0.1926)` | unread count, with white bold text |
| `switch` | `#34c759` | a switch that is on |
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

White text reaches 21.0 on `accent` and 15.1 on `accent-hover`. The count on `badge` is the designer's colour and stays under 4.5, so the button's spoken label says the number too. `selection` is for rings, borders and marks, not for small text on `background` (3.9). `muted-foreground` reaches only 3.8 on the darkest wallpaper colour, so text on the wallpaper uses `foreground`.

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

They live in `web-ui/src/components/ui/`. A screen uses these and does not restyle its own copy.

- **Button:** primary (black), secondary (see-through black fill), ghost, danger (red fill). Sizes: small 30px, medium 38px, large 43px, and a 36px icon-only one.
- **IconButton:** the 48px round glass control of the top bar, with a required label and an optional count.
- **Heading.**
- **Field** (label, hint, error), with **Input**, **Select** (the native one, with our chevron) and **Textarea**. A field is 44px high, or 36px in a dense row, on `card` with a thin line, so it reads on beige and on white. Focus is a `selection` ring.
- **Checkbox** and **Radio.** Their on state is black (`accent`).
- **Switch.** Its on state is green (`switch`).
- **Choice card:** a row or tile the person picks, such as an account, a service or a folder. White with a thin line; the chosen one has a 2px `selection` ring.
- **Disclosure** (a closed box that opens on its title) and **BackLink** (the link back to the page above).
- **Chip** (48px pill, icon, selected state), **Tag**, **Card**.
- **Notice:** a tinted box for info, warning, error or success, with an icon and an optional title.
- **Spinner.**
- **Dialog** (`panel` ground, `4xl` corners), and **ConfirmDialog** on top of it.
- **Menu:** the drop-down, on `glass-strong`. A right-click menu uses the same items and look, but its current row is blue (`selection`) with white text.
- **AppIcon.**

**AppIcon** draws an app's icon in the rounded square at any size. Today's catalog icons are not full-bleed, so the default is the icon centred on white at about 64% of the width, with a hairline edge.

## Layout

- **There is no dock.** The top bar is the whole navigation, fixed over the page: on the left one pill, App Store on Home and Home everywhere else; on the right the notifications bell, live resources, and the avatar. The avatar drop-down holds Settings only.
- **The middle of the top bar** is the search field in the Store. It is empty on every other page until global search exists.
- **Home** shows the wallpaper. Every other page has the plain `background`.
- **Width:** content is at most 1248px wide, with 24px at the sides, 16px on a phone.
- **Icons:** the bell, App Store, Home, search and category icons are the designer's own (`ui/DesignIcon.vue`, `assets/category-icons/`). Everything else is Lucide. The unread count sits at the top left of the bell.
- **Phones:** the left pill shrinks to its icon.
- **Page titles** use the page title style. Groups under them have a section title, and rows that belong together share one card, split by thin lines.
- **Settings** has plain grouped rows on the left, with a filled pill for the current one. They stay in view while the page scrolls. On a phone they are a strip of chips.
- **Screens before sign-in** (login, recovery, first setup) show the wallpaper, the wordmark and one white card with `4xl` corners.

## Store page

The prototype is a guide for the look, not for the content. The page shows what our catalog really has.

- **Category chips** are the catalog's own categories, in its order. There is no Games chip. A category with no apps on this box has no chip.
- **"Recently updated"** takes the place of the prototype's "Recently added". It holds apps that are new or got a new version, newest first.
- **"Popular"** takes the place of "Top installs". It is a list the store's editors pick, because we do not count installs.
- **"Quick start"** is the catalog's packs. The rule that a pack shows only when the box can run all of its apps stays (`APP_STORE.md` # Apps this box cannot run).
- **Covers** come from the catalog. An app without one gets a cover drawn from its icon.
- **No data, no section.** Until the catalog sends the update dates and the popular list, those two sections are not drawn.

## Dark mode

Planned, not built. Screens use only tokens, so it arrives as a second set of values under a `.dark` class. Starting values from the prototype: `background` `#121214`, `foreground` `#f2f2f7`, `muted-foreground` `#ffffff8c`, `card` `#29292d`, `panel` `#1f1f23`, `tag` `#ffffff1f`, `border` `#ffffff1a`, `glass` `#1c1c1e73`, and a white main button with black text.
