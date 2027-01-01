# Changelog

<!-- qegg:release 0.2.0 -->
## v0.2.0 - 2027-01-01

### 新功能

- [`bcfb151`](https://github.com/SuperQuail/QuailHarness/commit/bcfb151dbfa0665a6e24697d3dbd1b97056cef29): Windows 安装版内置 Linux x64 和 ARM64 的 SSH Runner。首次安装需确认，之后按需更新并保留旧版本。连接可以取消，也可选择直接使用手动部署的服务。

### 重构

- [`bcfb151`](https://github.com/SuperQuail/QuailHarness/commit/bcfb151dbfa0665a6e24697d3dbd1b97056cef29): 移除示例工作台和未开放的渠道设置，统一使用宿主提供的会话、模型与设置。整理入门指南、接口文档和验证步骤。

### 文档

- [`bcfb151`](https://github.com/SuperQuail/QuailHarness/commit/bcfb151dbfa0665a6e24697d3dbd1b97056cef29): 按工作台使用、分层设计和开发验证精简项目文档。数据库迁移测试直接对照 Ent 定义，文档检查覆盖目录入口和章节链接。

**Full Changelog**: https://github.com/SuperQuail/QuailHarness/compare/v0.1.0...v0.2.0
<!-- qegg:release:end -->

<!-- qegg:release 0.1.0 -->
## v0.1.0 - 2027-01-01

### 新功能

- [`2012480`](https://github.com/SuperQuail/QuailHarness/commit/2012480ad8097028002ba864455749e8698985e7): 首次发布 QuailHarness，支持在 Windows 工作台中管理多个项目、切换模型并委派编程任务。

### 测试

- [`46dd792`](https://github.com/SuperQuail/QuailHarness/commit/46dd792fe5d354d7a8fac449f9341e4079c21496): 在 Windows 构建机上验证工作台目录权限、PowerShell 输出和切换会话后的附件快捷键。
<!-- qegg:release:end -->
