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

## Manifest

```json
{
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

`runtime` is `process` (default), `http`, or `builtin`.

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
the folders again. Drop a new folder into `plugins/` and reload; no
server restart.

## Built-in

`tandem.activity` records `session-started`, `session-ended`,
`guest-joined`, `guest-left`, and `place-created`, and serves an
Activity panel in the web shell.
