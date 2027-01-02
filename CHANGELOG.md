# Changelog

<!-- qegg:release 0.3.0 -->
## v0.3.0 - 2027-01-02

### Features

- [`64c6d25`](https://github.com/SuperQuail/QuailHarness/commit/64c6d253af70e9732dbb35cd10fc3ba106964991): Windows 安装版会定期检查 GitHub 上的正式版本。点击标题栏的更新按钮可查看下载进度，安装包通过 SHA-256 校验后会在原目录更新并重启。

**Full Changelog**: https://github.com/SuperQuail/QuailHarness/compare/v0.2.0...v0.3.0
<!-- qegg:release:end -->

<!-- qegg:release 0.2.0 -->
## v0.2.0 - 2027-01-02

### Features

- [`5e2b42a`](https://github.com/SuperQuail/QuailHarness/commit/5e2b42a7ac501b79e10cbb887d2b3f6bebe4f879): Carry user instructions and verified progress across failed turns while keeping stopped tasks separate from active permissions. Automatic reviews use redacted script excerpts and bounded evidence requests to assess local builds and tests.
- [`0de0414`](https://github.com/SuperQuail/QuailHarness/commit/0de0414fda993564877c66caf59b2d235c6e94d2): Improve system prompt grounding, prefix-cache tool ordering, workspace AGENTS.md instructions, deferred tool discovery, structured JSON parsing resilience, tool error diagnostics, and compaction transcript encoding.
- [`7c004e9`](https://github.com/SuperQuail/QuailHarness/commit/7c004e950d0960bfbd36e3a843c776fbbd0ac968): Automatically approve verified local queries and output from reviewed jobs in the same task. Reviews now use task instructions, scoped script evidence and previous confirmations to reduce repeated prompts while keeping execution approvals single-use.

### Bug Fixes

- [`cd82fcd`](https://github.com/SuperQuail/QuailHarness/commit/cd82fcd3cfdf725f3e2f0b2841c3fe059eaa4f9f): Include the shared role prompts in the isolated Windows desktop build so the installer can be built from a clean checkout.

### Refactors

- [`650c1c7`](https://github.com/SuperQuail/QuailHarness/commit/650c1c703e3a0f121809184c8511ee9cfff2b98b): Removed built-in Git cloning from the workbench. Open an existing local folder or connect to a project over SSH.

**Full Changelog**: https://github.com/SuperQuail/QuailHarness/compare/v0.1.0...v0.2.0
<!-- qegg:release:end -->

<!-- qegg:release 0.1.0 -->
## v0.1.0 - 2027-01-02

### Features

- [`d855121`](https://github.com/SuperQuail/QuailHarness/commit/d8551214997e9b934c3741bcbd85633804d6ab46): Manage multiple projects and agent sessions in the Windows desktop app, choose models, and connect to remote projects over SSH. The installer includes Linux x64 and ARM64 runners. You can approve remote installation and updates or manage the runner yourself.
<!-- qegg:release:end -->
