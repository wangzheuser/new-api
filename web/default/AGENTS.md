# default 前端专有规范

修改 `web/default/` 时同时遵循父级 `web/AGENTS.md` 的通用规则，以下内容仅描述本目录与 `web/src` 不同的实现；从仓库根目录工作时也必须读取本文件。

- 使用 `web/default/package.json` 中的脚本；`web/package.json` 是工作区配置。默认构建和 CI 的 default 检查在 `web/default/` 中执行。
- 优先复用本目录已有组件及依赖；需要引入其他库时须评估维护性和与项目的兼容性。遵循父级组件复用与能力缺口说明要求。
- 本目录的 Axios `api` 拦截器处理认证及通用错误；`src/main.tsx` 的 Mutation 默认错误处理调用 `handleServerError`，QueryCache 对部分状态单独处理。修改时先阅读实际实现及调用方，保留错误响应契约和现有提示行为，按 HTTP 状态码给出适当的国际化提示，避免重复提示或将业务失败视为成功。现有 `handleServerError` 中完整错误对象输出存在凭据泄露风险，不得复制或新增这一行为。不要假定本目录已有 `web/src` 的 `createAppQueryClient`、`requireServerSuccess` 或 `meta.errorToast`，应按本目录代码核实；未来变更仍须遵循项目错误处理、安全及兼容性要求。
- `web/default/.oxlintrc.json` 当前未启用 `project/intl-locale`；语言参数仍须按父级要求转换、覆盖回归测试，不能仅凭 lint 通过断言已检查。
