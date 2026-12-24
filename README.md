# configctl - 配置发布器

`configctl` 是 etcd 统一配置中心的发布器命令，面向 GitOps 流程：集中 Git 配置仓库是唯一配置源码，配置的评审、修改和历史追溯都发生在 Git 仓库中；`configctl` 负责扫描、校验、编译整个项目的有效配置，把它作为不可变 release 写入 etcd，并通过项目级 `active` 指针原子激活。etcd 在此仅作为分发与存储层。

`configctl` 不属于应用运行时客户端，与业务 SDK（如 [tiles/config/configctl](https://github.com/CXeon/tiles)）通过显式版本化的 etcd 分发协议（[`protocol/v1`](protocol/v1) / [协议规范](docs/protocol-v1.md)）解耦。业务进程按协议读取当前 active release 中自身作用域的有效配置——运行时客户端不访问 Git、不解密 SOPS、不做分层合并，这些全部在发布阶段由本命令完成。

## 项目结构

```text
configctl/
├── cmd/configctl/         # CLI 入口（信号处理与装配）
├── protocol/v1/           # 公开、纯标准库（零第三方依赖）的 v1 etcd 分发协议包
├── internal/
│   ├── cli/               # 子命令解析、参数校验与 etcd 连接配置
│   ├── compiler/          # 目录扫描、YAML 解析、SOPS 解密、合并、脱敏渲染、JSON Schema 校验
│   └── publisher/         # etcd 不可变发布、回读校验与 CAS 激活/回滚
└── docs/protocol-v1.md    # 语言无关的 v1 协议规范与版本演进规则
```

## 安装

```bash
go install github.com/CXeon/configctl/cmd/configctl@latest
```

或从源码构建：

```bash
go build -o configctl ./cmd/configctl
```

## 命令一览

| 命令 | 作用 | 是否连接 etcd |
|------|------|--------------|
| `configctl validate` | 只读源仓库，执行目录、YAML、SOPS、合并、类型、完整性、单键大小上限与可选 schema 校验 | 否 |
| `configctl render` | 渲染指定服务/颜色/namespace 的有效配置，**始终脱敏**密钥值 | 否 |
| `configctl publish` | 校验并编译整个项目，写入 release 后原子切换 `active` | 是 |
| `configctl rollback` | 校验已存在 release 后，把 `active` 切回该 release | 是 |

辅助命令 `configctl help` 在标准输出列出全部子命令。

退出码约定：`0` 成功（含 `-h` 与 `help`）；`1` 校验或发布失败；`2` 用法错误（未知命令、缺失必填 flag、非法 `--release-id`、非法作用域或超时参数等）。

## 源配置仓库布局

### 目录即声明

配置仓库不使用额外项目清单：发布器扫描目录和文件名，目录本身即声明了服务、颜色和 namespace，配置维护者对目录、文件名和内容负责。

```text
config/
└── prod/china/acme/account/
    ├── _project/
    │   └── clear/
    │       ├── application.yaml
    │       ├── application.secrets.sops.yaml
    │       └── feature-flags.yaml
    ├── user/
    │   ├── clear/
    │   │   └── application.yaml
    │   └── blue/
    │       └── feature-flags.yaml
    └── file/
        └── clear/
            └── application.yaml
```

规则：

1. `--root` 指向项目根目录，项目由 `--env/--cluster/--company/--project` 四个维度标识（上例为 `prod/china/acme/account`）。
2. `_project/clear/` 是项目公共配置；第一版不支持 `_project/<非 clear>/`。
3. 除 `_project` 外的一级目录为服务名，二级目录为颜色。项目维度、服务名、颜色和 namespace 都必须匹配 `[A-Za-z0-9][A-Za-z0-9._-]*`（首字符必须是字母或数字，因此 `.`、`..` 这类特殊路径段被排除）。
4. `<namespace>.yaml` 是普通配置；`<namespace>.secrets.sops.yaml` 是同一 namespace 的 SOPS 加密密钥片段。密钥文件与普通文件以文件名后缀区分，不能互换。
5. 项目必须至少声明一个服务；每个实际服务必须提供 `clear/application.yaml`，即使内容是 `{}`。这声明服务存在，并确保它可以继承项目公共配置。
6. 非 `clear` 颜色以目录存在为准。某种颜色已部署但没有差异时，提交内容为 `{}` 的 `application.yaml` 作为显式存在标记（见上例 `file/clear/application.yaml`）。
7. 对某个服务/颜色生成的 namespace 集合，是项目公共 `clear`、服务 `clear` 和当前颜色目录中出现的 namespace 文件名的并集。上例中 `user/blue` 的有效 namespace 为 `application`（来自 `_project/clear` 与 `user/clear`）和 `feature-flags`（来自 `_project/clear` 与 `user/blue`）。客户端只读取业务实际需要的 namespace。
8. 未识别的文件、目录、名称格式，多文档 YAML（含 `---` 分隔的多个文档），空的 SOPS 文件，以及符号链接，均为发布错误。

### 合并语义

对服务 `user`、颜色 `blue`、namespace `application`，按下列优先级合并存在的源片段（低 → 高）：

```text
_project/clear/application
→ user/clear/application
→ user/blue/application
```

- 同一层的普通 YAML 与解密后的 SOPS YAML 先作为并列片段合并；同一叶子键（标量或数组）两侧都定义，或同一键一侧为叶子、另一侧为结构时，发布失败，防止密钥片段隐式覆盖普通配置；两侧均为结构时深度合并（见下方示例的 `database`）。
- map 深度合并；标量和数组由高优先级层整体覆盖，数组不会自动追加。
- 同一键在不同层的类型不一致（如一层是标量、另一层是 map）时发布失败。
- 各 namespace 独立，不跨 namespace 合并。
- 第一版不支持删除继承键。需要改变公共行为时，以明确业务值覆盖，例如 `enabled: false` 或空数组 `[]`；YAML `null` 是普通标量，只能覆盖取值，不能删除键。

示例。项目公共 `_project/clear/application.yaml`：

```yaml
log:
  level: info
replicas: 2
endpoints:
  - a.internal
  - b.internal
```

服务 `user/clear/application.yaml`：

```yaml
log:
  level: debug
endpoints:
  - c.internal
database:
  host: db-a.internal
  port: 3306
```

`user/clear/application.secrets.sops.yaml`（Git 中为密文，发布器在内存中解密）：

```yaml
database:
  password: <占位密钥值>
```

`user/blue/application.yaml`（显式存在标记）：

```yaml
{}
```

`user/blue/application` 的有效配置为：

```yaml
database:
  host: db-a.internal    # 继承服务 clear 层
  password: <占位密钥值>  # 同层并列合并：普通片段未定义该路径，来自密钥片段
  port: 3306
endpoints:
  - c.internal           # 数组整体覆盖，不追加
log:
  level: debug           # map 深度合并，服务层覆盖项目公共
replicas: 2              # 继承项目公共
```

反例（均为发布失败）：

- `user/clear/application.yaml` 与解密后的 `user/clear/application.secrets.sops.yaml` 都定义 `database.password` —— 同层普通/密钥片段冲突。
- 项目公共定义 `log: info`（标量），服务层定义 `log: {level: debug}`（map）—— 跨层类型冲突。

### 可选 schema 辅助文件

- schema 以 `<namespace>.schema.json` 放在服务的 `clear` 目录（例如 `user/clear/application.schema.json`），其他位置不识别。
- 一个 schema 作用于该服务全部颜色的同名 namespace；`user/blue/application` 同样受 `user/clear/application.schema.json` 约束。
- 没有 schema 时，发布仅执行通用结构校验；提供 schema 后，有效配置必须通过，否则发布失败。
- schema 编译离线且确定性：标准 `$schema` 方言标识由内置元 schema 解析，其余 `$ref` 引用必须是项目根目录内的本地文件；指向 HTTP(S) 或逃逸出项目根的引用被拒绝。

## 密钥处理（SOPS + age）

第一版采用 SOPS + age。Git 中的密钥只以 `*.secrets.sops.yaml` 密文保存：

- age **公钥**和 `.sops.yaml`（creation rules）可以提交到仓库：

  ```yaml
  # .sops.yaml
  creation_rules:
    - path_regex: \.secrets\.sops\.yaml$
      age: age1<发布者-age-公钥占位>
  ```

- age **私钥**不得进入 Git，只能放在授权发布者本机或未来 CI 的受保护密钥存储中。私钥文件路径通过 `SOPS_AGE_KEY_FILE`（或 `SOPS_AGE_KEY`）环境变量传给 `sops` 二进制，`configctl` 会继承调用方环境。
- 发布器仅在内存中解密密钥片段、编译并写入 etcd，不把明文写入日志、构建缓存或普通发布产物；`render` 与 `publish` 的错误信息只携带路径、作用域与错误类别，不携带配置值。
- SOPS 解决的是 Git 泄露风险；etcd 和运行进程仍持有真实密钥，因此它不替代后续的 Vault 或云密钥管理系统。未来引入密钥管理系统后，配置值可改为密钥引用，运行时密钥解析由独立组件负责。

## etcd 连接与凭证

- `--endpoints`：逗号分隔的 etcd 端点。生产环境强制合法的 `https://` URL 且包含非空主机名；etcd 仅在**内网**通过 mTLS 暴露，不经过 Nginx 等对外网关提供配置服务。
- `--cacert`：CA 证书 PEM 文件路径。
- `--cert` / `--key`：客户端证书与私钥 PEM 文件路径，必须成对提供（mTLS 客户端证书）。
- `--timeout`：单次命令总超时时间，默认 `30s`（必须为正值），作用于所有四个子命令的 SOPS 解密与 etcd 操作。
- `ETCD_USERNAME` / `ETCD_PASSWORD`：etcd 账号密码，只能通过环境变量传入、必须成对设置。凭证刻意不设命令行 flag，避免进入 shell 历史与进程列表。
- `--release-id`（publish/rollback）：小写 git object id（SHA-1 仓库 40 位或 SHA-256 仓库 64 位十六进制）。

## 四个命令

### validate

只读源仓库，执行目录、YAML、SOPS 解密、合并、类型、完整性、载荷大小上限与可选 schema 校验；不连接 etcd。

```bash
configctl validate \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account
```

成功输出编译目标数，例如 `validated 5 targets`。

### render

执行与 validate 相同的编译步骤，输出单个目标的有效配置 YAML。`--service` 必填；`--color` 默认 `clear`，`--namespace` 默认 `application`。

```bash
configctl render \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account \
  --service user --color blue --namespace application
```

**render 始终脱敏**：所有来自 SOPS 片段的叶子值一律替换为 `<redacted>`，不存在输出明文的开关。用于人工检查合并结果，不能作为发布数据来源。

### publish

校验并编译整个项目，把完整不可变 release 写入 etcd 后原子切换 `active`。即使只修改一个服务或一个颜色，也发布项目完整 release。

```bash
export ETCD_USERNAME=<发布账号占位>
export ETCD_PASSWORD=<发布密码占位>
configctl publish \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account \
  --endpoints https://etcd-1.internal:2379,https://etcd-2.internal:2379 \
  --cacert /etc/configctl/ca.crt \
  --cert /etc/configctl/client.crt \
  --key /etc/configctl/client.key \
  --release-id 4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f
```

发布步骤：

1. 扫描项目目录，解密 SOPS 并编译所有有效配置；任何错误立即退出且不修改 etcd。
2. 本地校验通过后，把每个有效配置与 manifest 逐条**不可变**写入 `releases/{release-id}` 前缀：事务只在键不存在时写入；配置键已存在时必须字节相同，manifest 已存在时其除 `createdAt` 外的发布内容必须一致（确保重复发布或并发冲突后重试同一 release 幂等），否则发布以冲突错误中止。
3. 回读校验已写入的 manifest 与每个条目的长度和内容校验和。
4. 用 etcd compare-and-swap 原子更新 `active` 为新的 release ID：首次发布比较 `active` 不存在，后续发布比较发布前捕获的修改版本号。
5. 比较失败表示并发发布，命令失败（`ErrConcurrentPublish`），需基于最新状态重试。

第 2 步的写入对客户端不可见，因为 `active` 仍指向旧 release；只有最后一步成功配置才生效，一次发布不会让客户端看到半成品。

### rollback

回滚不重新编译、不读取源码树：先校验目标 release 在 etcd 中的 manifest（含作用域、release ID、条目完整性）与每个条目的长度和校验和，再用同样的 compare-and-swap 把 `active` 切回该 release。

```bash
configctl rollback \
  --env prod --cluster china --company acme --project account \
  --endpoints https://etcd-1.internal:2379 \
  --cacert /etc/configctl/ca.crt \
  --cert /etc/configctl/client.crt \
  --key /etc/configctl/client.key \
  --release-id 1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c
```

## etcd 分发协议（v1）与三类键

完整规范见 [docs/protocol-v1.md](docs/protocol-v1.md)，Go 标准库实现见 [`github.com/CXeon/configctl/protocol/v1`](protocol/v1)。

```text
/configctl/v1/{env}/{cluster}/{company}/{project}/active
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/manifest
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/{service}/{color}/{namespace}
```

`release-id` 是配置仓库的 Git 提交 SHA；manifest 记录源提交、作用域和每个条目的内容校验和。三类键的值：

- **`active`**：原始 SHA 文本（无引号、无 JSON 包装），例如：

  ```text
  4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f
  ```

- **`releases/{release-id}/manifest`**：JSON manifest（etcd 中为紧凑编码，此处展开示意）：

  ```json
  {
    "schemaVersion": 1,
    "releaseId": "4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f",
    "sourceCommit": "4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f",
    "scope": {"env": "prod", "cluster": "china", "company": "acme", "project": "account"},
    "createdAt": "2026-10-16T09:30:00Z",
    "entries": [
      {"service": "file", "color": "clear", "namespace": "application", "sha256": "5f2d6a9c0e8b4d7f1a3c5e9b2d4f6a8c0e2b4d6f8a1c3e5b7d9f1a3c5e7b9d1f", "size": 96},
      {"service": "user", "color": "blue", "namespace": "application", "sha256": "1c3e5a7b9d0f2b4c6e8a0d2f4b6c8e0a2d4c6b8a0e2c4a6e8c0a2e4c6a8e0d2f", "size": 154},
      {"service": "user", "color": "blue", "namespace": "feature-flags", "sha256": "9b7d5f3a1c8e6a4c2e0b9d7f5a3c1e8b6a4c2e0f9d7b5a3c1e8f6a4c2b0d9e7f", "size": 88},
      {"service": "user", "color": "clear", "namespace": "application", "sha256": "3e7a1d5f9c2b8e4a6d0c7f3b5e9a1d7c4f6b2e8a0d5c3f7b9e1a5d4c8f2b6e0a", "size": 120},
      {"service": "user", "color": "clear", "namespace": "feature-flags", "sha256": "0a4e8c2b6d1f9a3e7c5b0d8f2a6e4c9b3d7f1a5e9c2b6d4a8f0e3c5b7a9d1f2e", "size": 132}
    ]
  }
  ```

- **`releases/{release-id}/{service}/{color}/{namespace}`**：单个确定性 JSON 对象，即合并后的最终有效配置（对象键排序稳定、编码确定），例如 `releases/{release-id}/user/blue/application`：

  ```json
  {"database":{"host":"db-a.internal","password":"<解密后的真实密钥>","port":3306},"endpoints":["c.internal"],"log":{"level":"debug"},"replicas":2}
  ```

  注意：配置键的值包含解密后的真实密钥，这是运行时账号只读边界敏感的直接原因（见下节）。

## 权限模型

- etcd 仅在内网通过 mTLS 暴露；不经过 Nginx 对公网提供服务。
- **发布账号**拥有项目配置前缀（`/configctl/v1/{env}/{cluster}/{company}/{project}/`）的**写**权限。
- **运行时服务账号**拥有项目配置前缀的**只读**权限。
- **隔离边界是项目**：etcd 原生授权只支持精确键与前缀，而键空间中 `releases/{release-id}` 位于 `{service}` 之前，“跨所有 release 只读单个服务前缀”无法用静态授权表达，因此可授予的最小粒度就是项目前缀。同项目内任意服务在技术上可读取其他服务的有效配置（含解密后的密钥），这是第一版接受的已知互信边界；后续引入密钥管理系统、etcd 中仅保存密钥引用后，项目内互信不再意味着密钥可被横向读取。
- 凭证分离：直接 etcd 访问、SOPS 私钥访问、发布权限和业务服务运行权限应分别持有，不得共用。

## 运维注意事项（etcd 存储）

- **存储随发布线性增长**：每次发布都把项目全部有效配置复制到新的 release 前缀下，第一版不清理旧 release（保留安全回滚窗口），清理策略以后单独设计。规划 etcd 配额时按“项目有效配置总量 × 保留的发布数”估算，并定期执行压缩（compaction）与碎片整理（defragmentation）。
- **单键 1.5MB 上限**：单个配置键的值受 etcd 默认 1.5MB 请求上限约束；`configctl` 在本地预检 1,500,000 字节上限，超限时发布失败，应拆分 namespace，而不是调大上限。
- **压缩窗口**：运行时客户端按“revision 被压缩即全量重同步”设计，压缩策略不会造成配置丢失；但压缩窗口过短会放大全量读流量，应覆盖正常发布周期。

## CI 集成契约（不绑定厂商）

CI 平台的选型与 `configctl` 命令无关：本文件定义的命令行契约是固定的，任何 CI 平台落地时只需要执行同样的命令。未来 push 触发的发布流程契约：

1. 检出被推送的准确 commit；
2. 从受保护的 CI 密钥存储注入 SOPS identity（age 私钥）与 etcd 发布凭证；
3. 先执行 `configctl validate`；
4. 再执行 `configctl publish --release-id <full-commit-sha>`；
5. 任一命令非 0 退出都不得改变 `active`，并使 CI 任务失败。

步骤 3 → 4 的顺序保证校验失败时不会打开 etcd 写路径；`publish` 自身的原子激活步骤保证任何发布中途失败都不会改变 `active`。

## 运行测试

```bash
go test -race -count=1 ./... -v
```

测试使用嵌入式 etcd 与桩解密器，不需要外部集群、真实密钥或 `sops` 二进制。

## 许可证

[MIT License](LICENSE)
