# The dashboard's new design

- **Status:** done
- **Date:** 2026-12-23
- **Specs touched:** docs/specs/DESIGN.md (new), docs/specs/WEB_UI.md, docs/specs/DASHBOARD.md, docs/specs/APP_STORE.md, docs/specs/SETTINGS.md, docs/specs/FILES.md, docs/specs/INSTALL_STEPS.md, docs/specs/DECISIONS.md, docs/specs/NEXT.md

The dashboard leaves the Oatmeal style ([oatmeal-theme.md](oatmeal-theme.md), [oatmeal-element-idioms.md](oatmeal-element-idioms.md)) for the designer's new one. It is a restyle: apart from the changes listed here, every page keeps its structure, its words and what it does.

## What was done

- **Tokens and fonts.** `web-ui/src/style.css` has the new colours, corners, shadows and motion. Google Sans and Geom are bundled, with their licences. The olive colours, Inter and Instrument Serif are gone.
- **Shared parts.** `web-ui/src/components/ui/` has one version of each: buttons, form fields, switches, radios, dialogs, menus, notices, chips, app icons. Every screen uses them.
- **Layout.** The dock is gone. The top bar holds App Store or Home, the notifications, live resources and the avatar menu, which has Settings only.
- **Home.** A wallpaper and one grid of large icons, with no Household and Yours groups. A failed app, or one that needs setup, has a warning mark that opens its settings. A stopped app is greyed out. The app menu opens by right-click or long press.
- **Store.** A banner, category chips, pack cards, and a shelf of cover cards per category. Search is in the top bar. A cover is drawn from the app's icon, because the catalog has no covers yet.
- **One Install and one Open button.** The household install option and the "shared" wording for apps are gone from the UI. The API did not change.
- **All other pages** have the new look: Settings, the app page, the install steps, custom apps, login, recovery and first setup.
- **One type scale.** Tailwind's own size names have our values in `style.css` (13, 15, 16, 18, 22 and 32px), and pages use the names instead of arbitrary sizes.
- **A lasting style guide.** `DESIGN.md` has page recipes and a table of which button to use. `AGENTS.md`, `docs/dev/web-ui.md` and `docs/dev/code-review.md` point to it.

## How it maps to the specs

- `DESIGN.md` is the source of truth for the look. `DECISIONS.md` 2026-12-23 has the four decisions: the new style, no dock, one block of apps, one Install button.
- Fonts stay self-hosted, for a box with no internet (`WEB_UI.md` # Styling).

## Known gaps & deviations

- **The designer drew Home and the Store only.** The other pages follow the same rules without a design of their own.
- **Checked with made-up data**, in headless Chrome at computer and phone sizes, and five pages in Firefox at computer size. Not run against a real box, and not in Safari.
- **The unread count** is white on the designer's green, under the 4.5:1 text contrast. The button's spoken label also says the number.
- **Community and Automation** have no icon from the designer, so they use Lucide icons.
- **An admin can no longer install a new app for everyone from the dashboard.** When a shared copy of an app exists, the Store shows only Open, so a person cannot install their own copy from there.
- **Cloud still has the Oatmeal style**, so the two do not match for now.

## What's next

1. The catalog sends the update date, the popular list, covers, and category icons and colours. Then the Store shows "Recently updated" and "Popular".
2. Real covers and banner art.
3. Search on the dashboard (`NEXT.md`).
4. Dark mode (`DESIGN.md` # Dark mode), folders and drag and drop on Home.
5. A pass over the phone layout, and a way to show household and personal apps again (`NEXT.md`).
