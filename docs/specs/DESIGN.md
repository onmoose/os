# Design: the dashboard's visual style

> The source of truth for how the dashboard looks: colour, type, shape, depth, motion, and the shared parts every screen is built from. `WEB_UI.md` owns the stack. `DASHBOARD.md` owns what is on each screen and what it does. This doc replaces the Oatmeal / olive style (`DECISIONS.md` 2026-07-01).

## How to use this guide

Read it before you change or add a page. Build the page from the shared parts (# Shared parts) and the tokens (# Tokens), and follow the matching page recipe (# Page recipes). A restyle keeps a page's structure and words. Ask the maintainer before you add a visible element that nobody asked for.

The style started from a designer's prototype of two screens, Home and the Store. **The prototype guides the look, not the content.** A page shows what moose really has and does. Its settings window, lock screen, app windows and wallpaper, animation and grid controls were not copied: our Settings are pages.

## Not built yet

- Folders on Home.
- Drag and drop on Home.
- More than one Home page.
- Search on Home (`NEXT.md`). Only the Store has a search field.
- Dark mode (# Dark mode).

## Principles

- **The apps carry the colour.** Our own controls are black, white, and see-through white. Colour comes from the wallpaper, app icons, covers, category icons and status.
- **Soft shapes, few lines.** Prefer a filled shape to a border. Use a thin line only to split rows or to edge a white icon on a white ground.
- **One token, one meaning.** Screens use the named tokens below, never a raw hex value or a Tailwind palette colour such as `amber-50`. Colours that are data (a category's colour, an app's accent, a person's avatar colour) and the dark ground of the Store banner art are the exceptions.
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

The sizes are Tailwind's own names with our values, set once in the `@theme` block. Use the class name. Do not write an arbitrary size such as `text-[0.9375rem]`, and do not add a new `text-*` name: `cn()` reads an unknown `text-<name>` as a colour and drops classes.

| Role | Size / line | Weight | Class |
|---|---|---|---|
| Page title | 32 / 40 | 500 | `text-3xl` (`Heading`, the default) |
| Dialog title | 22 / 28 | 700 | `text-2xl` (`Dialog` sets it) |
| Section title | 18 / 23 | 700 | `text-lg` (`Heading :level="3"`) |
| App name, chip, large button, phone field | 16 / 24 | 500 or 700 | `text-base` |
| Body, field, button, menu row, row name | 15 / 22 | 400 or 500 | `text-sm` |
| Secondary: hint, description under a label, date, group label, tag, small button | 13 / 18 | 400 or 500 | `text-xs` (a tag uses `text-xs/4`) |

A label of one line may set its own line height, such as `text-base/5` under an icon. Text in a field is `text-base` on a phone, so iOS does not zoom the page. A few sizes are special and stay written out: the wordmark (`Heading :level="1"`), the Store banner title, the pack card title and the log lines (12px).

### Shape, depth, motion

- **Corners** override Tailwind's own scale: `md` 10px, `lg` 12px, `xl` 16px (covers, cards), `2xl` 20px (menus), `3xl` 28px (the notifications, live resources and search pop-ups), `4xl` 32px (banners, dialogs, the cards before sign-in). Buttons, chips, tags and the top bar controls are fully rounded. An app icon's corner is 26.19% of its width, at every size.
- **Heights:** top bar controls and chips 48px, large buttons 43px, medium 38px, small 30px, fields 44px (36px in a dense row).
- **Shadows:** `shadow-pop` (`0 30px 80px -20px #0000004d`) for pop-ups, `shadow-dialog` (`0 40px 100px -20px #00000059`) for dialogs, `shadow-tile` (`0 2px 6px #0000000f, 0 16px 32px -12px #00000040`) for a hovered icon. Cards at rest have none.
- **Motion:** `ease-spring` (`cubic-bezier(.34, 1.36, .5, 1)`) for press and hover on icons and round controls, `ease-soft` (`cubic-bezier(.16, 1, .3, 1)`) for things that open. Menus and pop-ups open in 120ms (`animate-menu`), dialogs in 240ms (`animate-dialog`). Pages have no transition. With reduced motion set, the wallpaper, the banner, icons and pop-ups do not move. Spinners still spin.

## Shared parts

They live in `web-ui/src/components/ui/`. A screen uses these and does not restyle its own copy.

- **Button:** primary (black), secondary (see-through black fill), ghost, danger (red fill). Sizes: small 30px, medium 38px, large 43px, and a 36px icon-only one.
- **IconButton:** the 48px round glass control of the top bar, with a required label and an optional count.
- **DesignIcon:** the designer's own icons.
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
- **Menu:** the drop-down, on `glass-strong`. **ContextMenu**, the right-click menu, uses the same items and look, but its current row is blue (`selection`) with white text, or red for a danger row.
- **AppIcon.**

Other parts that several pages share sit in `components/`, such as `PermissionList`, `AISlotPicker` and the steps in `components/install/`.

**AppIcon** draws an app's icon in the rounded square at any size. Today's catalog icons are not full-bleed, so the default is the icon centred on white at about 64% of the width, with a hairline edge.

## Layout

- **There is no dock.** The top bar is the whole navigation, fixed over the page: on the left one pill, App Store on Home and Home everywhere else; on the right the notifications bell, live resources, and the avatar. The avatar drop-down shows the person's name and role, and holds Settings.
- **The middle of the top bar** is the search field in the Store. It is empty on every other page.
- **Home** and the screens before sign-in show the wallpaper. Every other page has the plain `background`.
- **Width:** content is at most 1248px wide, with 24px at the sides, 16px on a phone. A page with one column is narrower (`max-w-xl` or `max-w-2xl`), and Settings keeps its content pane at `max-w-3xl`.
- **Icons:** the bell, App Store, Home and search icons (`ui/DesignIcon.vue`) and most category icons (`assets/category-icons/`) are the designer's own. Community and Automation, and everything else, use Lucide. The unread count sits at the top left of the bell.
- **Phones:** the left pill shrinks to its icon. The phone layout gets its own pass later. A known example is the Store search field, which is narrow there.
- **Page titles** use the page title style. Groups under them have a section title, and rows that belong together share one card, split by thin lines.
- **Settings** has plain grouped rows on the left, with a filled pill for the current one. They stay in view while the page scrolls. On a phone they are a strip of chips.
- **Screens before sign-in** (login, recovery, first setup) show the wallpaper, the wordmark and one white card with `4xl` corners.

## Page recipes

Each recipe says what most pages do today. For a new page, copy the named page.

### A settings page

A page title (`Heading`), one intro line (`text-sm text-muted-foreground`), then groups. A group is a section title (`Heading :level="3" as="h2"`) over one `Card`. The rows of a card are split by `divide-y divide-border` and padded `px-5 py-3.5` or `py-4`. A row has a name, a description under it (`text-xs text-muted-foreground`), and its control on the right. Page sections are spaced `space-y-6`, and the parts of one section `space-y-3` or `space-y-4`. Copy `views/settings/NotificationsSection.vue`.

### A list with rows

One `Card as="ul"` with thin lines between the rows. A row reads left to right: icon or logo, then the name (`text-sm font-medium`) with a second line (`text-xs text-muted-foreground`), then the status or the actions. A status is a small dot and words, never colour alone. Actions are small buttons, and they wrap under the name when there is no room (`flex-wrap`, `min-w-0 flex-1`). A row that only opens a page is one link with a chevron at the end. Rows with actions: copy `views/settings/LLMProvidersSection.vue`. Rows that are links: copy `views/settings/InstalledAppsSection.vue`.

### A form

- One column. Each field is a `Field`: label above, control, hint below, error below the hint. Ask for what the person knows first. Put rare settings in a `Disclosure`.
- An optional field says "(optional)" in its label. A required app setting has a red `*`.
- An error about one field goes on the field. An error about the whole form goes above the buttons: a red line, or a `Notice tone="error"` in an install step.
- The main button is disabled until the form can be sent. While it sends, it is disabled and its label says so ("Saving…").
- In a page, a card or a dialog, the buttons sit at the bottom right: **Cancel** or **Back** (ghost) first, then the main button.
- In a small form that opens inside a list row, the buttons sit under the fields on the left: the main button first, then **Cancel**.

Copy `views/settings/EmailAddSection.vue` with `components/install/MailAddForm.vue`.

### An install step

From top to bottom: the app's icon, name and "Step N of M"; on the first step, the info box with size and permissions; warnings (`Notice`); the question as the page title; the answer; errors; a thin line; then the buttons on the right, both large. The left one is **Cancel** on the first step and **Back** after it. The right one is **Continue**, or **Install** on the last step. When it is disabled, a line says what is still missing. One need per step (`INSTALL_STEPS.md`). Copy `views/InstallSetupView.vue`.

### A page before sign-in

`AuthScreen` (wallpaper and wordmark) with one `AuthCard`. A section title (`Heading :level="3" as="h2"`), one line of text if needed, the fields, one large button as wide as the card, the error under it (`role="alert"`), and at the end a quiet ghost link such as "Forgot password?". Copy `Login.vue`.

### States

| State | What to show | Copy from |
|---|---|---|
| Loading | "Loading…" in `text-sm text-muted-foreground`, where the content will be | `views/settings/NotificationsSection.vue` |
| Empty list | one muted line, such as "Nothing installed yet." | `views/settings/InstalledAppsSection.vue` |
| Empty page whose job is to add something | a card with a title, one line and the add button | `views/settings/LLMProvidersSection.vue` |
| Load error | a red line (`text-sm text-destructive`), with **Try again** when trying again can help | `views/settings/EmailAddSection.vue` |
| Disabled | the control at half opacity; if the reason is not clear, say it next to the control | `views/InstallSetupView.vue` |
| Pending | the button is disabled and its label says what happens ("Adding…"), or has a `Spinner` | `views/AppDetailView.vue` |

Words on screen follow the "we are not a NAS" rule (`STORAGE.md`): no pools, volumes or parity.

### Which button

| Button | When to use it |
|---|---|
| Primary (black) | The one main action: Install, Continue, Save, Add account, Open. **One per page or dialog.** A pack page is the exception: each app in it has its own Install or Open. |
| Secondary (grey) | Other actions of the same weight: row actions (Edit, Rename, Send test), Try again, Stop service, a second choice beside the primary. |
| Ghost (no fill) | Stepping away or a quiet action: Cancel, Back, the `BackLink`. With `text-destructive`, the button that **starts** a delete or uninstall. |
| Danger (red fill) | Only the button that **confirms** a delete or uninstall. |
| Plain text link | Going somewhere: a page, a website, the logs. `text-link` on its own, underlined inside a sentence. Not for actions that change something. |

Size: large at the bottom of a step or a form page, medium for a page's own actions, small in rows.

**Deleting** takes two presses. The first is a ghost button with red words. It opens a box right under the row, tinted `bg-destructive/10`, that names what goes and what else changes, with the red **Delete** and then **Cancel**. Copy `views/settings/EmailSection.vue`. A big action that is not a delete, such as updating the box or going back to an earlier version, asks with `ConfirmDialog`. Copy `views/settings/SystemSection.vue`. Do not use `window.confirm`.

## Store page

The prototype is a guide for the look, not for the content. The page shows what our catalog really has.

- **Category chips** are the catalog's own categories, in its order. A category with no apps on this box has no chip.
- **Pack rows** are the catalog's sections of packs, with the catalog's titles. The rule that a pack shows only when the box can run all of its apps stays (`APP_STORE.md` # Apps this box cannot run).
- **Covers** come from the catalog. An app without one gets a cover drawn from its icon.
- **Recently updated** is a section of cover cards in the grid a category shelf uses. **Popular** is a section of app rows (a 96px icon, the name, one line and a category tag), up to four to a line. The titles come from the catalog. Neither has **Show all**, because there is no page behind it.
- **No data, no section.** The page draws only the sections the catalog sends.

## Dark mode

Planned, not built. Screens use only tokens, so it arrives as a second set of values under a `.dark` class. Starting values from the prototype: `background` `#121214`, `foreground` `#f2f2f7`, `muted-foreground` `#ffffff8c`, `card` `#29292d`, `panel` `#1f1f23`, `tag` `#ffffff1f`, `border` `#ffffff1a`, `glass` `#1c1c1e73`, and a white main button with black text.
