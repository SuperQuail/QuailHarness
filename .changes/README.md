# Change records

Include a record with every change covered by [`[changes].scope`](../.quailegg.toml).
Write one file per independent outcome directly in `.changes/`. Use up to three
lowercase words or numbers joined by hyphens, such as `desktop-updates.md`.

```markdown
---
type: feat
scope: desktop
packages:
  npm@quail-harness-desktop: minor
---

Added in-app updates on Windows so you can upgrade QuailHarness from the title bar.
```

## Write for users and developers

Write every entry in **English**, including the body passed to `qegg commit`.

1. **Lead with the change and its impact.** On the first line, say what users can now do or what stopped failing. For `core`, `app` or CLI changes, name the affected API or flag in backticks and explain how its behavior changed.
2. **Use one sentence.** Start with a verb such as *Added*, *Fixed* or *Removed*. Add a second sentence only for a limitation, workaround or migration step, especially for breaking changes.
3. **Scope is optional.** Use any module or feature name for `scope`, or omit it. Set `release: false` for engineering, CI or documentation notes that should accompany the next release without triggering a bump.

| Avoid | Prefer |
| --- | --- |
| Click the update button, wait for the download, then restart. | Added in-app updates on Windows so you can upgrade QuailHarness from the title bar. |
| Updated `client.go` and its tests. | Fixed `Client.Close()` so it returns even when a request is pending. |
| Refactored the CLI. | Renamed `--dir` to `--workspace`. Update scripts that pass the old flag. |

## How records appear on GitHub

The first matching rule determines the section. The optional `scope` appears as a bold label
with its original spelling. Keep the summary clear on its own because QuailEgg omits that
label in `CHANGELOG.md`. The release tools supply headings, bullets and links.

| GitHub section | Rule |
| --- | --- |
| Breaking Changes | Any package in **this record** requests `major`, regardless of `type` |
| Features | `feat` |
| Bug Fixes | `fix` |
| Improvements | `perf`, `refactor`, `style`, `revert` |
| Engineering & Docs | `build`, `ci`, `docs`, `test`, `chore` and any future unrecognized type |

This example shows the Markdown sent to GitHub. Empty sections are omitted.
Two spaces keep the migration step inside the breaking change's bullet.

```markdown
## Breaking Changes

- **cli**: Removed `--dir`.

  Use `--workspace` instead.

## Features

- **desktop**: Added in-app updates on Windows. ([`64c6d25`](https://github.com/example/project/commit/64c6d253af70e9732dbb35cd10fc3ba106964991), [#6](https://github.com/example/project/pull/6) by @octocat)

## Bug Fixes

- Fixed a crash when reopening a session. ([#7](https://github.com/example/project/pull/7))

## Improvements

- **ssh**: Reduced the delay when reconnecting over SSH.

## Engineering & Docs

- Documented how to build the installer offline.

**Full Changelog**: [v0.9.0...v1.0.0](https://github.com/example/project/compare/v0.9.0...v1.0.0)
```

## Choose a version bump

List affected [package keys](../.quailegg.toml) under `packages`. Use `go@github.com/superquail/quailharness`
for Go APIs and the CLI, and `npm@quail-harness-desktop` for the Windows app. Choose `patch` for fixes,
`minor` for compatible features or `major` for breaking changes. The largest bump requested by
releasing records sets the shared version. With `release: false`, QuailEgg still records the package
and level but ignores the bump when calculating the version. Use `patch` for routine maintenance.

```markdown
---
type: ci
release: false
packages:
  npm@quail-harness-desktop: patch
---

Moved Windows verification to the publish job so release PRs open without waiting for a build.
```

Run `qegg check` and `qegg plan`. See the [release workflow guide](../docs/development.md#发布工作流维护) for previews and formatter tests.
