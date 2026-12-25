# configctl

`configctl` 是面向 GitOps 的配置编译与发布工具：集中 Git 仓库是唯一配置源码，所有评审、修改与历史追溯都在 Git 中完成；`configctl` 负责扫描目录、解密密钥片段、执行分层合并与校验，并将整套有效配置作为不可变 release 写入 etcd，最后通过项目级 `active` 指针原子激活。

`configctl` 不属于应用运行时客户端，与业务 SDK（如 [tiles/config/configctl](https://github.com/CXeon/tiles)）通过显式版本化的 etcd 分发协议解耦——业务进程只按协议读取编译好的最终有效配置，不访问 Git、不解密 SOPS、不做运行时合并。

**延伸文档**：[v1 分发协议规范](docs/protocol-v1.md) · [为什么选择 SOPS + age](docs/secrets-sops-age.md) · [`protocol/v1` 参考实现](protocol/v1)

---

## 快速开始

### 安装

```bash
go install github.com/CXeon/configctl/cmd/configctl@latest
```

或从源码构建：

```bash
go build -o configctl ./cmd/configctl
```

### 命令一览

| 命令 | 作用 | 是否连接 etcd |
|------|------|--------------|
| `validate` | 扫描源仓库并执行目录、YAML、SOPS、合并、载荷上限与 Schema 校验 | 否 |
| `render` | 渲染单个目标的有效配置 YAML（密钥值**始终脱敏**为 `<redacted>`） | 否 |
| `publish` | 校验并编译整个项目，不可变写入 release，回读校验后 CAS 原子切换 `active` | 是 |
| `rollback` | 校验 etcd 中既有 release 的完整性和校验和，CAS 将 `active` 切回该 release | 是 |
| `help` | 在标准输出列出全部子命令 | 否 |

退出码约定：`0` 成功（含 `-h`/`help`）；`1` 校验、编译或发布失败；`2` 用法错误（未知命令、缺失必填参数、非法作用域/`--release-id`/`--timeout` 等）。

### 常用示例

**1. 校验配置仓库（不连接 etcd）**

```bash
export SOPS_AGE_KEY_FILE=~/.config/sops/age/keys.txt

configctl validate \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account
```

**2. 预览单个目标的合并结果（始终脱敏，不可用作发布源）**

```bash
configctl render \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account \
  --service user --color blue --namespace application
```

**3. 发布整个项目 release 并原子激活**

```bash
export SOPS_AGE_KEY_FILE=~/.config/sops/age/keys.txt
export ETCD_USERNAME=<发布账号>
export ETCD_PASSWORD=<发布密码>

configctl publish \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account \
  --endpoints https://etcd-1.internal:2379,https://etcd-2.internal:2379 \
  --cacert /etc/configctl/ca.crt \
  --cert /etc/configctl/client.crt \
  --key /etc/configctl/client.key \
  --release-id 4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f
```

**4. 回滚到历史 release（不读源仓库、不重新编译）**

```bash
configctl rollback \
  --env prod --cluster china --company acme --project account \
  --endpoints https://etcd-1.internal:2379 \
  --cacert /etc/configctl/ca.crt \
  --cert /etc/configctl/client.crt \
  --key /etc/configctl/client.key \
  --release-id 1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c
```

### 公共参数与连接约束

- **作用域参数**：`--env`、`--cluster`、`--company`、`--project` 必填；`render` 另需 `--service`（`--color` 默认 `clear`，`--namespace` 默认 `application`）。
- **超时控制**：`--timeout` 默认 `30s`（必须为正值），作用于四个子命令的 SOPS 解密与 etcd 操作。
- **发布版本**：`--release-id`（`publish`/`rollback` 必填）必须是小写 Git Object ID（40 位 SHA-1 或 64 位 SHA-256）。
- **etcd 与 mTLS**：`--endpoints` 强制合法 `https://` URL 且包含非空主机名（多个用逗号分隔）；`--cacert` 指定 CA PEM；`--cert` 与 `--key` 必须成对提供。
- **etcd 凭证**：仅通过环境变量 `ETCD_USERNAME` 和 `ETCD_PASSWORD` 成对传入，刻意不设命令行 flag，防止进入 shell 历史与进程列表。

---

## 配置仓库规范

### 目录即声明

仓库无需额外项目清单，目录和文件名本身即声明了服务、颜色与 namespace：

```text
config/
└── prod/china/acme/account/              # --root 指向项目根
    ├── _project/
    │   └── clear/                        # 项目公共配置（仅支持 clear）
    │       ├── application.yaml
    │       ├── application.secrets.sops.yaml
    │       └── feature-flags.yaml
    ├── user/
    │   ├── clear/
    │   │   ├── application.yaml          # 每个服务必填（无内容可写 {}）
    │   │   └── application.schema.json   # 可选：约束该服务所有颜色的同名 namespace
    │   └── blue/
    │       └── feature-flags.yaml        # 非 clear 颜色无差异时提交 {} 的 application.yaml 标记存在
    └── file/
        └── clear/
            └── application.yaml
```

核心规则：
- 项目必须至少声明一个服务，每个服务必须提供明文 `clear/application.yaml`（即使内容为 `{}`）；
- 作用域、服务名、颜色、namespace 均须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]*$`；
- `<namespace>.yaml` 为普通配置，`<namespace>.secrets.sops.yaml` 为同 namespace 的 SOPS 密文片段；
- 某服务/颜色生成的有效 namespace 集合 = `_project/clear` ∪ 服务 `clear` ∪ 当前颜色目录中出现的 namespace 并集；
- 未识别文件/目录、符号链接、空 SOPS 文件、多文档 YAML（含 `---` 分隔的多个文档）均直接报错。

### 分层合并语义

对 `user/blue/application`，按优先级（低 → 高）依次覆盖合并：

```text
_project/clear/application  →  user/clear/application  →  user/blue/application
```

- **同层合并**：普通 YAML 与解密后的 SOPS YAML 并列合并；同层同一叶子键同时出现，或一侧为标量/数组而另一侧为 map 时发布失败（防止密钥片段隐式覆盖普通配置）；
- **跨层合并**：map 深度合并；标量和数组由高层整体覆盖（数组不追加）；跨层类型冲突（map vs 标量/数组）发布失败；
- **不支持删除继承键**：YAML `null` 视作普通标量覆盖值，不删除键；需关闭公共开关请显式设业务值（如 `enabled: false` 或 `[]`）；
- **各 namespace 独立**，不跨 namespace 合并。

<details>
<summary>展开查看完整合并示例</summary>

`_project/clear/application.yaml`：
```yaml
log:
  level: info
replicas: 2
endpoints: [a.internal, b.internal]
```

`user/clear/application.yaml` + `user/clear/application.secrets.sops.yaml`（解密后）：
```yaml
# application.yaml
log:
  level: debug
endpoints: [c.internal]
database:
  host: db-a.internal
  port: 3306

# application.secrets.sops.yaml（解密后）
database:
  password: <secret>
```

`user/blue/application.yaml`：`{}`

最终 `user/blue/application` 有效配置：
```yaml
database:
  host: db-a.internal   # 继承服务 clear 层
  password: <secret>    # 同层来自密钥片段
  port: 3306
endpoints: [c.internal] # 数组整体覆盖
log:
  level: debug          # map 深度合并
replicas: 2             # 继承项目公共
```

</details>

### 可选 JSON Schema 校验

- 放置在 `<service>/clear/<namespace>.schema.json`，作用于该服务**全部颜色**的同名 namespace；
- 编译离线且确定性：标准 `$schema` 使用内置元 schema；其余 `$ref` 仅允许指向项目根目录内的本地文件，拒绝 HTTP(S) 或逃逸项目根的引用；
- 校验失败仅输出目标路径、JSON Pointer 和违反的 keyword，不回显配置值。

---

## 密钥处理（SOPS + age）

本工具选用 **SOPS + age** 实现 Git 静态密文存储，选型背景与方案对比见 [docs/secrets-sops-age.md](docs/secrets-sops-age.md)。

### 1. 生成 age 密钥与日常使用

```bash
# 1) 安装工具（macOS 示例；Linux 可用发行版包管理器或 GitHub Releases）
brew install age sops

# 2) 生成私钥（权限 0700 / 0600，放在配置仓库目录之外）
mkdir -p ~/.config/sops/age && chmod 700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt && chmod 600 ~/.config/sops/age/keys.txt

# 随时从私钥重新导出公钥（age1...）
age-keygen -y ~/.config/sops/age/keys.txt
```

将公钥写入配置仓库根目录的 `.sops.yaml`（**公钥和 `.sops.yaml` 可以安全提交到 Git**）：

```yaml
creation_rules:
  # 按环境隔离：越具体的路径规则放越前面
  - path_regex: ^prod/.*\.secrets\.sops\.yaml$
    age: >-
      age1<核心发布者公钥>,
      age1<离线恢复公钥>
  - path_regex: \.secrets\.sops\.yaml$
    age: >-
      age1<开发者A公钥>,
      age1<开发者B公钥>
```

加解密与运行 `configctl`（建议始终显式设置 `SOPS_AGE_KEY_FILE`，避免不同系统默认路径差异）：

```bash
export SOPS_AGE_KEY_FILE=~/.config/sops/age/keys.txt

# 加密新建的密钥文件
sops -e -i prod/china/acme/account/user/clear/application.secrets.sops.yaml

# 交互编辑已有密文（保存后自动重加密）
sops prod/china/acme/account/user/clear/application.secrets.sops.yaml

# configctl 会直接继承 SOPS_AGE_KEY_FILE 或 SOPS_AGE_KEY 环境变量
configctl validate --root ... --env prod ...
```

### 2. 无 CI 阶段的私钥管理最佳实践

核心原则：**不要多人共享同一把私钥**。SOPS 支持为同一文件配置多个公钥，每人独立持有私钥即可协作：

1. **一人一钥，私钥不出本机**：有权限的成员各自在本地 `age-keygen`，仅把公钥提交到 `.sops.yaml`；增删人员时更新公钥列表并执行 `sops updatekeys <file>`（人员离职或私钥疑泄时同步轮换业务密码本身）。
2. **按环境拆分规则**：用 `.sops.yaml` 的 `path_regex` 隔离 `dev/` 与 `prod/`，避免普通研发持有生产解密能力。
3. **本机安全与离线恢复（Break-glass）**：
   - 私钥放在配置仓库之外、权限 `0600`，开启本机全盘加密（FileVault / LUKS）；
   - 配置仓库 `.gitignore` 显式忽略 `keys.txt`、`*.agekey` 防误提交；
   - 专门生成一把离线恢复密钥，公钥配进 `prod` 规则、私钥存入团队密码管理器（如 1Password / Bitwarden），平时不落盘，仅极端恢复时通过 `SOPS_AGE_KEY` 临时注入。
4. **后续接入 CI 平滑收口**：为 CI 单独生成一对 age 密钥，公钥加入 `.sops.yaml` 并执行 `sops updatekeys`，私钥存入 CI 加密 Secret；稳定后即可从 `prod` 规则中移除个人公钥（只保留 CI 公钥 + 离线恢复公钥）。

### 3. 运行时脱敏边界

`configctl` 仅在内存中解密并写入 etcd，不写入临时文件、日志或构建缓存；`render` 始终脱敏，任何错误信息均不携带配置值或 SOPS stderr。

---

## 分发协议、安全与运维

### etcd 分发协议（v1）

完整键空间、Manifest 结构与演进规则见 [docs/protocol-v1.md](docs/protocol-v1.md)，纯标准库 Go 实现见 [`protocol/v1`](protocol/v1)。

```text
/configctl/v1/{env}/{cluster}/{company}/{project}/active
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/manifest
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/{service}/{color}/{namespace}
```

- **不可变发布与幂等重试**：`releases/{release-id}/...` 仅在键不存在时写入；配置键内容一致、或已存 manifest 除 `createdAt` 外发布内容一致时幂等通过，否则报 `ErrReleaseConflict`；
- **原子激活**：全部配置与 manifest 写完并回读验证长度与 SHA-256 后，单次 CAS 更新 `active`（并发冲突报 `ErrConcurrentPublish`，重试即可）。

### 权限模型与运维要点

- **网络与账号**：etcd 仅在内网通过 mTLS 暴露；发布账号拥有项目前缀 `/configctl/v1/{env}/{cluster}/{company}/{project}/` 写权限，业务服务账号拥有同前缀只读权限（SOPS 私钥、发布凭证与运行账号分离）。
- **项目级互信边界**：因 `releases/{release-id}` 位于 `{service}` 之前，etcd 静态前缀授权最小粒度为项目级；同项目服务在技术上可互读有效配置，这是第一版接受的互信边界。
- **存储与上限**：第一版不自动清理旧 release（保留回滚窗口），需按“有效配置总量 × 保留发布数”规划 etcd 配额并定期 compaction/defrag；单键受 etcd 1.5 MiB 限制，`configctl` 在本地预检 `1,500,000` 字节上限，超限请拆分 namespace。

### CI 集成契约

`configctl` 不绑定特定 CI 平台，流水线按以下固定步骤调用即可：

1. 检出触发发布的精确 Git commit；
2. 从 CI 加密 Secret 注入 `SOPS_AGE_KEY` 与 `ETCD_USERNAME`/`ETCD_PASSWORD`（及 mTLS 证书）；
3. 执行 `configctl validate`（校验不通过则中止，绝不触碰 etcd）；
4. 执行 `configctl publish --release-id <full-commit-sha>`；
5. 任一步骤返回非 `0` 退出码即判定发布失败，且不改变当前 `active`。

---

## 开发与测试

```text
configctl/
├── cmd/configctl/         # CLI 入口（信号处理与依赖装配）
├── protocol/v1/           # 公开、纯标准库（零第三方依赖）的 v1 分发协议包
├── internal/
│   ├── cli/               # 子命令调度、参数校验与 etcd 连接构建
│   ├── compiler/          # 扫描、YAML 加载、SOPS 解密、合并、脱敏渲染与 Schema 校验
│   └── publisher/         # 不可变写入、回读校验与 CAS 激活/回滚
└── docs/
    ├── protocol-v1.md     # v1 etcd 分发协议规范
    └── secrets-sops-age.md # SOPS + age 选型说明
```

运行全量测试（使用嵌入式 etcd 与桩解密器，无需外部集群或本地安装 `sops`）：

```bash
go test -race -count=1 ./... -v
```

## 许可证

[MIT License](LICENSE)
