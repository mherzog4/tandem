# Tandem plugins

Plugins extend the host without restarting it. A plugin is a folder with
`plugin.json` and either a process entry or an HTTP base URL. Built-in
plugins run in-process.

## Layout

```
$TANDEM_DATA_DIR/plugins/<name>/
  plugin.json
  run                 # process runtime (executable)
```

`tandem serve` installs the example `activity-log` plugin on first start.
Installed folders stay inside this directory: names cannot contain path
separators, and symlinks that escape the plugin root are refused.

## Manifest

```json
{
  "api": "v1",
  "name": "activity-log",
  "title": "Activity log",
  "description": "Records session events.",
  "version": "1.0.0",
  "runtime": "process",
  "entry": "run",
  "required": false,
  "hooks": ["session-started", "guest-joined"],
  "panels": [{"id": "activity", "title": "Activity"}],
  "tools": [{"name": "tail", "description": "Recent lines"}]
}
```

`runtime` is `process` (default), `http`, or `builtin`. `api` may be
omitted or `v1`. Process `entry` must be a relative path inside the
plugin folder. HTTP `entry` must be an `http` or `https` URL without
credentials.

## Install

Admin only:

```
tandem plugin install ./my-plugin
tandem plugin install https://github.com/example/tandem-plugin.git
tandem plugin list
tandem plugin enable activity-log
tandem plugin disable activity-log
tandem plugin reload
tandem plugin remove my-plugin
```

The same operations are on the host API:

| Method | Path | Role |
|--------|------|------|
| GET | `/api/plugins` | signed-in |
| POST | `/api/plugins/install` `{path}` or `{url}` | Admin |
| POST | `/api/plugins/reload` | Admin |
| POST | `/api/plugins/<name>/enable` `/disable` `/reload` `/remove` | Admin |
| GET | `/api/plugins/<name>/panel/<id>?placeId=` | Viewer+ on that place |

Git URLs must be `https`, `http`, `git`, `ssh`, or `git@host:path`.
Leading `-`, `file://`, `ext::`, embedded passwords, `..`, and shell
metacharacters are rejected. Clone runs `git` with an argument vector,
hooks disabled, and `protocol.file.allow=never`.

Built-in names `tandem.activity` and `tandem.domain` cannot be installed
over or removed.

## Process protocol (API v1)

The host starts `entry` with `TANDEM_PLUGIN_API=v1` and speaks one JSON
object per line on stdin/stdout.

| Host → plugin | Plugin → host |
|---------------|---------------|
| `{"type":"hello","api":"v1"}` | `{"ok":true,"type":"ready"}` |
| `{"type":"hook","event":"session-started","payload":{…}}` | `{"ok":true}` |
| `{"type":"tool","name":"tail","args":{}}` | `{"ok":true,"data":…}` |
| `{"type":"panel","id":"activity"}` | `{"ok":true,"html":"…"}` |

A plugin that fails hello is left unloaded. A **required** plugin that
fails to load is reported at reload; disabling a required plugin is
refused.

## HTTP runtime

`entry` is a base URL. The host POSTs the same JSON bodies to
`/hook`, `/tool`, and `/panel`.

## Hot reload

`POST /api/plugins/reload` (Admin) stops every plugin process and loads
the folders again. Install, enable, disable, and remove also reload the
running host so open places pick up the change. Drop a new folder into
`plugins/` and reload; no server restart.

## Built-in

`tandem.activity` records `session-started`, `session-ended`,
`guest-joined`, `guest-left`, and `place-created`, and serves an
Activity panel in the web shell.

`tandem.domain` is the Domain Board. It renders a panel for a place and
reads or writes `DOMAIN.md` (and `domain.yaml`) inside that place's
workspace:

- a session place uses the worker cwd
- a `defaults` / `workspace` thing may point at an absolute directory
- otherwise the host uses `$TANDEM_DATA_DIR/places/<placeId>`

Viewers can read the board. Editors and Admins can add, confirm, and
delete cards. `None` has no access. Writes stay on `DOMAIN.md` and
`domain.yaml`; a symlink that escapes the workspace is refused.

Classic `tandem claude` Domain Board serialization and relay guest
links are unchanged.
