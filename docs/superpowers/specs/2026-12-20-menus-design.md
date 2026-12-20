# Menu improvements — short design

## Why
The main menu is a flat, fixed list of 11 options: it shows actions that can't
apply right now (Start while running, Enable and Disable together), its header
only says whether the watcher runs, and rare options weigh the same as everyday
ones. Two upload preferences can only be changed by editing `gotohp.config`.

## Goals
- Main menu that adapts to the current state and shows the key facts at the top.
- A "More" menu for rare actions and the two preferences the user wants:
  **Set date from file name** and **Delete after upload**.
- Both preferences actually change what the watcher does.

## Non-goals
- Other gotohp preferences (storage saver, quota, proxy, exclude pattern,
  live photos, threads, recursive, force upload, file filter): left out on
  purpose.
- Any change to command-line commands or flags; the folders and accounts menus
  stay as they are.

## Approaches
1. **Store both preferences in `gotohp.config`** (gotohp's own file, through its
   `ConfigManager` setters) and have uploads read them. — *Chosen.* Delete after
   upload already lives there (`delete_from_host`), and gotohp's own app sees
   the same values.
2. Keep our own settings file next to `watch_dirs.txt`. Rejected: a second
   place for the same switch, and `delete_from_host` already exists in gotohp.
3. Only show the settings and leave uploads on defaults. Rejected: toggles that
   do nothing.

## Design
Main menu (single-digit choices, items change with state):

```
  Google Unlimited  <version>
  Watcher     running in the background | stopped
  Account     <selected e-mail> | none — sign in under Google accounts
  Folders     <n> watched
  Auto-start  on | off
  [1] Start in the background | Stop the background watcher
  [2] Run in this window
  [3] Backup status
  [4] Activity log
  [5] Watched folders
  [6] Google accounts
  [7] Turn auto-start on | off
  [8] More…
  [0] Exit
```

More menu:

```
  [1] Set date from file name: on|off  — use dates like IMG_20240131_… instead of the file's modified time
  [2] Delete after upload: on|off      — remove local files once Google has them (asks to confirm turning on)
  [3] Re-scan and upload everything again (asks to confirm)
  [4] Check for updates
  [0] Back
```

- Toggling a preference saves it to `gotohp.config` immediately. If the
  watcher is running, the menu says the change applies when it next starts and
  offers to restart it.
- Uploads read `set_date_from_filename` from `gotohp.config` (the vendored
  gotohp already applies it per file); `delete_from_host` keeps working as now,
  and `--delete` still turns deletion on for one run.
- "Auto-start on/off" in the header comes from whether the startup entry exists.

## Left to the builder
Exact wording, colors, how the startup-entry check is done per OS, tests
(menu rendering for each state; the date preference reaching uploads).
