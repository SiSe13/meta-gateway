---
name: github-release-preflight
description: "在提交、推送、创建版本标签或触发 GitHub Actions 发布前，按仓库规范检查变更范围、测试和发布门禁；不替代用户授权执行远端写入。"
---

# GitHub 发版前校验

在用户准备提交、推送 GitHub、创建 release tag 或发布 Actions 时，先核对本次变更是否可安全交付。普通代码修改不需要因此跑完整审计；按变更风险选择检查，并在发布前完成仓库要求的全套门禁。

## 工作区与范围

1. 确认仓库根目录，阅读适用的 `AGENTS.md`、`CONTRIBUTING.md` 和相关 workflow。
2. 检查 `git status --short --branch`、未暂存 diff、暂存 diff 和未跟踪文件。区分本次任务改动与用户已有改动；不要清理、覆盖或顺手提交无关文件。
3. 只 stage 本次明确要提交的路径。检查 `git diff --cached` 后再提交；禁止用 `git add -A` 或 `git commit -a` 混入其他改动。
4. 若范围或意图不清楚，先询问。验证失败、未运行或被跳过的检查要如实报告，不得描述成“全部通过”。

## 选择检查

- 先看仓库文档和 workflow 的当前定义，不复制过时命令。
- 只改文档、配置或单一业务域时，运行对应的格式、静态检查、测试和构建；使用真实受影响模块的测试，不用无关的全量测试代替针对性验证。
- 改动跨模块、公共行为、数据迁移、鉴权/计费/转发、构建或 CI 时，扩大验证范围，并检查相邻调用链与回归测试。
- Web 源码有改动时，按 `AGENTS.md` 的 Web 门禁验证；若构建产物由源码生成，重建并检查产物 diff，避免源码与发布包不一致。
- 创建 release tag 前，按 `AGENTS.md` 的完整交付质量门运行所有要求项，包括 Web、Go、race、Compose 和生成文档检查；不能以本地局部测试通过替代 CI。
- 相互独立且不会争用同一工作区/产物的检查可并行；有先后依赖的检查仍按顺序执行。

## CI 与发版

1. 对“CI 慢”的问题，先读取最近一次可比 workflow run 的 job/step 耗时和日志，定位最长 job、缓存命中与等待时间；没有数据时先明确不确定性。
2. 优化实际瓶颈时保留测试覆盖、质量门、权限和 workflow 依赖关系。可调整缓存、并行拆分独立测试或减少重复工作；不得通过删测试、降低检查强度或绕过 CI 绿灯来换速度。
3. 本仓库的 CI 定义在 `.github/workflows/ci.yml`，发布流程在 `.github/workflows/release.yml`。发版必须确认同一 tag 的 CI 已成功，保持 `wait-for-ci` 保护；不要绕过失败或运行中的 CI。
4. 检查版本号、tag 格式、变更日志、生成产物和远端 tag 是否已存在。不要移动或覆盖已发布 tag；需要重发时使用新的版本号。

## Git 操作边界

- 该 Skill 只负责校验和给出下一步；它本身不授予 commit、push、创建 tag、发布 release 或重跑 workflow 的权限。
- 仅在用户明确要求相应操作时执行该操作。推送前再次检查分支、暂存内容和目标 remote；禁止 force push，除非用户明确要求。
- push/tag 后核对远端 commit、tag 指向及对应 Actions 结果。报告失败的 job 和剩余风险，不把排队或运行中的 workflow 说成通过。

## 仓库规则

提交信息遵守 `commit-strategy`：中文 Conventional Commit，按可独立回滚的业务边界拆分。新增表单字段、数据库列、路由/代理热路径等改动，遵守 `AGENTS.md` 中对应的不变量和必须运行的测试。
