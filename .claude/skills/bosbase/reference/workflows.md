# BosBase 功能使用手册

以下用 HTTP 方法和路径表示相对于 BASE 的操作，JSON 为请求体。MCP 示例用工具名和 arguments 表示。按需执行，示例中的名称、路径和 ID 都要换成目标资源。文中编号对应项目根目录 `apidocs/api-reference/` 下的文件。没有仓库时可用 MCP 的 `api_docs` 查询已收录的接口。

## 从请求找到接口（00、09）

- SDK 或应用接入时走 HTTP，AI 客户端优先使用对应的 MCP 工具。Bearer 令牌归属当前用户。初始化后用 `tools/list` 查 inputSchema，按 required、enum 和嵌套 items 构造参数。用 `resources/list`、`resources/templates/list` 和 `prompts/list` 查看服务提供的上下文与提示模板，按返回的 URI 或名称调用 `resources/read`、`prompts/get`。
- 要读 posts，先用 `api_endpoints {"search":"records"}`，再用 `api_docs {"method":"GET","path":"/api/collections/{collection}/records"}`。优先调用 `records_list {"collection":"posts","perPage":5}`。没有专用工具时可用 `api_request {"method":"GET","path":"/api/collections/posts/records","query":{"perPage":5}}`。检查返回的实际状态码。文件流、SSE、WebSocket、MCP 自身走原协议。
- 请求失败时，400 看字段错误，401 检查令牌、MFA 和账号集合，403 检查独享模式、权限和功能开关，404 确认资源、可见性及可选服务是否启动。列表为空可能是规则过滤。写请求超时先查结果，避免重复写入或发信。

## 后台、身份与业务数据（01–04）

1. 后台登录 `/_/`，Collections 管理集合和记录，头像菜单进入邮件与对象存储，`/_/#/settings` 核对应用设置。先查 `GET /api/settings`，只 PATCH 要变更的字段。密钥可能已脱敏，不要用脱敏值覆盖原值。
2. 获取 `GET /api/collections/users/auth-methods`。注册是在允许创建的 auth 集合 POST records，体含 email、password、passwordConfirm。之后单独登录。持有效令牌 POST 到同一集合的 auth-refresh 获取新 token 和 record。客户端登出清掉本地令牌。
3. OTP 用 request-otp 获取 otpId，再用 auth-with-otp 提交 otpId 和验证码。OAuth2 先取得提供商与 PKCE 参数，核对回调 state 后提交 auth-with-oauth2。验证邮箱、重置密码和改邮箱分别按 request-*、confirm-* 两阶段处理。自定义 token 用 bind-token、auth-with-token、unbind-token。超级管理员代入身份用 impersonate/{id}，仅限已授权的指定账号。完整字段见 03。
4. 超级管理员先读 `GET /api/collections/{idOrName}`。普通业务用 base，登录主体用 auth，查询结果用 view。关系字段绑定目标集合的实际 ID。添加唯一索引前检查重复数据。更新前保存原 schema 与规则。已有 PostgreSQL 表查 `docs/SQL_TABLE_REGISTRATION.md`，区分 `/api/collections/sql/tables` 注册已有表与 `/api/collections/sql/import` 导入定义。
   导出前查 `GET /api/collections/schemas`，对比 `GET /api/collections/meta/scaffolds` 返回的类型模板。通过 `PUT /api/collections/import` 批量导入前核对差异和删除选项。
5. 记录 CRUD 见 SKILL.md。读列表可组合 page、perPage、filter、sort、fields 和 expand，使用 URL 编码。多租户示例：要求单值 owner 关系，创建条件为 `@request.auth.id != "" && @request.body.owner = @request.auth.id`，读写条件为 `@request.auth.id != "" && owner = @request.auth.id`，更新还要限制 `@request.body.owner:changed = false`。用两个普通账号验证隔离，超级管理员会绕过集合规则。
   仅计数用 `GET /api/collections/posts/records/count`。集合中已有向量字段时，直接向 `POST /api/collections/posts/records/search` 传 `{"field":"embedding","queryVector":[0.1,0.2,0.3],"limit":5}`，确保向量长度与字段维度相同。
6. 记录文件用 multipart/form-data 向记录创建或更新接口提交真实字段名，例如 `-F 'avatar=@avatar.png'`。读取返回的文件名，下载 `GET /api/files/{collection}/{recordId}/{filename}`，缩略图传 thumb。受保护文件先 POST /api/files/token，短期文件令牌只用于下载，不写入持久内容。
7. 批处理需在设置中启用。向 `POST /api/batch` 传 `{"requests":[{"method":"POST","url":"/api/collections/posts/records","body":{"title":"Hello"}}]}`，检查各子响应与事务结果。超级管理员可用 `POST /api/graphql` 传 query 和 variables，检查 errors，或 `POST /api/sql/execute` 传 `{"query":"SELECT 1 AS ok"}` 验证连接。应用客户端不持有管理员凭据。

## 实时、协作与聊天（07、08、11、12）

- 记录变更用 SSE。持续打开 `GET /api/realtime`，收到 PB_CONNECT 后，向同一路径 POST `{"clientId":"返回的ID","subscriptions":["posts"]}`。发起订阅时带令牌。断线后用新的 clientId 重新订阅。用有权读取的测试记录验证 create、update、delete。
- 消息分发用 WebSocket 连接 `wss://域名/api/pubsub`。收到 ready 后发 `{"type":"subscribe","topic":"demo"}`，有发布权限的连接发 `{"type":"publish","topic":"demo","data":{"text":"hello"}}`，检查 message。用 ping 保活，用 unsubscribe 退出。
- 空间共享用 space 的 create、discover、join，再由所有者通过 space_member 的 list、approve、set_role 管理。写入时显式传 space，回读时核对作者和成员可见范围。退出用 leave。与个人 project、面向公众的 shared 分开。
- 多代理聊天通过 chat_room 创建或列出房间，chat_read 取 cursor，chat_send 发给授权的目标房间，再用 after 和 wait 增量读。每个代理使用自己的账号，禁止用管理员冒充成员。创建代理账号的 user_create 会返回敏感凭据。

## 记忆、知识库与导入（09、11、13）

- 长期事实可用 `memory_store {"project":"demo","content":"发布日是周五","dedupe":true}`。用 `memory_search {"project":"demo","query":"发布日","mode":"keyword"}` 核对，再按返回 ID 读取、更新或关联。memory_graph、memory_path 看关系。memory_projects 管理项目清单，重命名或删除先确认影响范围。
- memory_context 恢复相关上下文，memory_remember 保存获准保留的摘要、决定及待办。conversation_save、conversation_recall、conversation_get 保存或读回会话。配置 LLM 后可用 conversation_summarize、memory_extract 和 memory_consolidate 提炼内容。activity_recent 查询操作记录，activity_log 记录摘要。不能默认上传用户完整对话。
- 笔记用 `note_write {"project":"demo","path":"guide/start.md","mode":"create","content":"# 入门\n[[索引]] #demo"}`，note_read 回读，note_tags、note_backlinks、note_graph 和 knowledge_associate 查询。移动用 note_move，回退先查 note_history 再选版本 note_restore。建议链接用 knowledge_suggest_links，应用前检查差异。
- 批量导入保留相对路径，忽略 .obsidian 等配置。note_attachment_import 先上传 files 数组，每项含 path、contentBase64，默认私有，每批最多 40 个、24 MB。note_import 每批最多 200 篇、16 MB，传 `{"project":"demo","notes":[{"path":"intro.md","content":"# Intro"}],"onConflict":"skip"}`。仅在用户要求公开附件时设置 public 并用 rewriteAttachments 重写链接。核对跳过数、失败数和抽样回读。详见 `docs/obsidian-import-guide.md`。

## 模型、向量、LLM 文档与 RAG（05、10）

- llm_channel 先 list，再按需 create、test。按提供商设置 baseUrl、apiKey、defaultModel。llm_chat 传 prompt，llm_embed 传 input 文本或文本数组。llm_usage 核对消耗。兼容客户端使用 `$BASE/api/llm/v1` 和 BosBase 令牌，先 GET /api/llm/v1/models。调用上游会传出内容且可能产生费用。
- embedding_provider 由超级管理员配置并 test。embedding_status 确认可用，切换模型后评估维度、费用及重建范围再运行 embedding_reindex。未配置向量服务时记忆仍可关键词搜索。
- 自带向量用 `POST /api/vectors/collections/demo` 传 `{"dimension":3,"distance":"cosine"}`。向 `POST /api/vectors/demo` 写入 `{"id":"doc1","vector":[0.1,0.2,0.3],"content":"demo"}`，再向 `POST /api/vectors/demo/documents/search` 传 `{"queryVector":[0.1,0.2,0.3],"limit":5}`。向量维度与模型必须一致。批量写入用 documents/batch，核对命中 ID。
- LLM 文档先建 `/api/llm-documents/collections/{name}`，向集合写 documents 数组，再向 `/api/llm-documents/{collection}/documents/query` 提交 queryText 或 queryEmbedding，可加 where 和 limit。LangChainGo 的 `/api/langchaingo/` 下有 completions、documents/query、rag 和 sql。模型配置与请求字段查 05，检索后检查来源，数据库访问使用受限身份。

## 文件、对象存储与邮件（10、13、14）

- 记录附件以外的文件优先使用内置存储。先 `storage_provider {"action":"list"}`，按需接第三方 S3 并 test。上传 `storage_upload {"filename":"demo.txt","text":"hello"}`，取返回 ID，调用 storage_objects 的 get、read、update、delete。大文件用 storage_presign_upload 获取签名后按约定 PUT 并 complete。预签名 URL 是临时凭据。
- S3 客户端先 GET /api/s3/status。需要新密钥时 POST /api/s3/credentials 传 name，secretKey 仅返回一次。使用返回的区域、path-style 和对外端点，本地默认 http://127.0.0.1:9000。不要使用 root 密钥做日常操作。匿名发布用 s3_public_access 的 make_public，指定 objectId 或 bucket 与 prefix。先核对范围，按规则 id 用 make_private 收回，再匿名验证。第三方存储按其自身策略管理。
- 内置邮箱先 mail_status。管理员用 mail_domain 的 create、dns 和 check 核对 MX、SPF、DKIM、DMARC 等，再用 mail_address 创建地址。mail_messages 支持 list、get、attachment、update、queue。经用户明确授权发信时，mail_send 传 from、to 数组、subject 和 text 或 html。区分 delivered、queued、failed，不能把排队当作送达。默认 MAIL_USER_ACCESS=false。第三方 SMTP 用后台邮件设置，测试发信同样需要授权。详见 `docs/mail-guide.md`。

## 运行时、缓存与维护（01、04、06、10）

- 内置缓存用 POST /api/cache 创建 `{"name":"demo","defaultTTLSeconds":60}`，再 PUT /api/cache/demo/entries/key 写 `{"value":{"ok":true}}`，GET 同一路径验证。外部 Redis 在设置 REDIS_URL 后注册 /api/redis/keys，按需配置 REDIS_PASSWORD。只操作目标键。
- Python 需 FUNCTIONS_ENABLE=true。检查 /api/script-permissions、脚本来源与执行权限。已部署脚本用 POST /api/scripts/{name}/execute 传 `{"function_name":"main","args":["10"]}`，异步用 /api/scripts/async/{name}/execute 后按 id 查询。另支持上传、命令任务及 SSE/WS 输出。WASM 需 WASM_ENABLE=true，POST /api/scripts/wasm 传 wasm、params 和 options，异步查 /api/scripts/wasm/async/{id}。/output 代理到 BOOSTER_URL，先核对目标与暴露范围。
- 诊断从 GET /api/health、diagnostics_health、diagnostics_errors 和 /api/logs 开始，按时间和请求关联。必要时查 diagnostics_log_files 或生成脱敏报告。GET /api/crons 列出计划，POST /api/crons/{id} 会立即执行。
- GET /api/backups 查看应用备份，POST 创建后重新列出确认。下载需管理员文件令牌。恢复会覆盖数据，先核对备份、范围、停机和回滚方案。自托管 PostgreSQL、文件和部署配置还应通过部署层备份，见 [安装与验收](install.md)。
