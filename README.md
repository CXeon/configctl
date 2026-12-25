# configctl

`configctl` 是一个把 Git 里的配置文件检查、合并并发布到 etcd 的命令行工具。

日常改配置都在 Git 仓库里提 PR、做 review；发布时运行 `configctl`，它会扫描项目目录、在内存中解密密码文件、把公共配置/服务配置/染色配置合并成最终结果，作为一份完整的新版本写进 etcd，确认无误后再一次性切换生效。

业务进程（比如接入 [tiles/config/configctl](https://github.com/CXeon/tiles) 的服务）只需要从 etcd 读取这份已经合并好的最终配置，不需要访问 Git、不需要解密，也不用自己做配置合并。

**相关文档**：[etcd 分发协议规范（v1）](docs/protocol-v1.md) · [为什么选 SOPS + age 管理密码](docs/secrets-sops-age.md) · [`protocol/v1` Go 代码实现](protocol/v1)

---

## 快速开始

### 安装

```bash
go install github.com/CXeon/configctl/cmd/configctl@latest
```

或者下载源码本地编译：

```bash
go build -o configctl ./cmd/configctl
```

### 命令一览

| 命令 | 做什么 | 会连 etcd 吗 |
|------|--------|-------------|
| `validate` | 检查本地配置仓库有没有写错（目录结构、YAML 语法、SOPS 解密、合并冲突、文件大小和 Schema） | 否 |
| `render` | 预览某个服务（指定颜色和配置文件）合并后的最终配置，方便人工核对；里面的密码会自动打码成 `<redacted>` | 否 |
| `publish` | 检查并合并整个项目的配置，写入 etcd 生成新版本，核对完之后一次性切换生效 | 是 |
| `rollback` | 检查 etcd 里某个历史版本完好无损后，把当前生效版本切回这个历史版本 | 是 |
| `help` | 列出所有子命令 | 否 |

退出码说明：`0` 表示成功；`1` 表示配置校验或发布失败；`2` 表示命令行参数传错了（比如缺必填项、命令拼错、版本号格式不对）。

### 常用命令示例

**1. 发之前先本地检查一遍（不连 etcd）**

```bash
export SOPS_AGE_KEY_FILE=~/.config/sops/age/keys.txt

configctl validate \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account
```

**2. 预览某个服务合并出来的最终配置（密码自动打码，只用来人工核对）**

```bash
configctl render \
  --root config/prod/china/acme/account \
  --env prod --cluster china --company acme --project account \
  --service user --color blue --namespace application
```

**3. 把整个项目发布到 etcd 并切换生效**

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

**4. 出问题时回滚到历史版本（直接切 etcd 指针，不读本地仓库）**

```bash
configctl rollback \
  --env prod --cluster china --company acme --project account \
  --endpoints https://etcd-1.internal:2379 \
  --cacert /etc/configctl/ca.crt \
  --cert /etc/configctl/client.crt \
  --key /etc/configctl/client.key \
  --release-id 1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c
```

### 参数和连接说明

- **项目定位**：`--env`、`--cluster`、`--company`、`--project` 必填；`render` 还要填 `--service`（`--color` 默认 `clear`，`--namespace` 默认 `application`）。
- **版本号 `--release-id`**：`publish` 和 `rollback` 必填，直接传这次发布对应的完整 Git commit ID（小写 40 位或 64 位十六进制）。
- **超时 `--timeout`**：默认 `30s`（必须大于 0），防止 SOPS 或 etcd 卡住不退出。
- **etcd 地址与证书**：`--endpoints` 必须用 `https://`（多个用逗号隔开）；`--cacert` 传 CA 证书，`--cert` 和 `--key` 必须成对传。
- **etcd 账号密码**：只能用环境变量 `ETCD_USERNAME` 和 `ETCD_PASSWORD` 成对传入，故意不做成命令行参数，避免密码留在 shell 历史和 `ps` 进程列表里。

---

## 配置仓库怎么组织

### 目录结构

不用额外写清单文件，目录和文件名本身就代表了服务、染色和配置名（namespace）：

```text
config/
└── prod/china/acme/account/              # --root 指向这一层
    ├── _project/
    │   └── clear/                        # 整个项目的公共配置（只能放 clear 里）
    │       ├── application.yaml
    │       ├── application.secrets.sops.yaml
    │       └── feature-flags.yaml
    ├── user/                             # 服务名：user
    │   ├── clear/                        # 默认（基线）环境
    │   │   ├── application.yaml          # 每个服务必须有（没内容就写 {}）
    │   │   └── application.schema.json   # 可选：校验该服务所有颜色的 application 配置
    │   └── blue/                         # 染色环境：blue
    │       └── feature-flags.yaml        # 如果某颜色没差异配置，放个 {} 的 application.yaml 占位即可
    └── file/                             # 服务名：file
        └── clear/
            └── application.yaml
```

基本规矩：
- 项目里至少要有一个服务，每个服务都必须有 `clear/application.yaml`（哪怕里面只写 `{}`，用来声明这个服务存在）；
- 目录名和文件名只允许字母、数字、`.`、`_`、`-`，且必须以字母或数字开头；
- 普通配置叫 `<名字>.yaml`，加密密码文件叫 `<名字>.secrets.sops.yaml`；
- 某个服务/颜色最终会生成哪些配置，等于「项目公共 `_project/clear` + 该服务 `clear` + 该颜色目录」里出现过的所有配置名的并集；
- 多余的未知文件、软链接（symlink）、空的加密文件、用 `---` 拼在一个文件里的多段 YAML，检查时都会直接报错拦截。

### 配置怎么合并

比如要生成 `user` 服务、`blue` 颜色的 `application` 配置，按下面顺序从左往右覆盖：

```text
_project/clear/application  →  user/clear/application  →  user/blue/application
```

合并规则：
- **同一层的普通文件和加密文件**：会合并到一起，但如果两边写了同一个配置项（比如都写了 `database.password`），直接报错——防止密码文件和普通文件互相悄悄覆盖；
- **不同层之间**：对象（map）按字段递归合并；普通值和数组由后面的层**整体替换**（数组不会自动往里追加）；如果同一字段上一层是普通值、下一层突然变成对象，直接报错；
- **不支持“删除继承的配置项”**：YAML 里写 `null` 只是把值改成空，不会删掉这个键；想关掉公共配置里的某个功能，直接覆盖成明确的值（比如 `enabled: false` 或 `[]`）；
- **不同配置名（namespace）互相独立**，不会跨文件合并。

<details>
<summary>点这里看一个完整的合并例子</summary>

`_project/clear/application.yaml`（项目公共）：
```yaml
log:
  level: info
replicas: 2
endpoints: [a.internal, b.internal]
```

`user/clear/application.yaml` + `user/clear/application.secrets.sops.yaml`（服务默认）：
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

最终给 `user / blue / application` 生成的配置：
```yaml
database:
  host: db-a.internal   # 来自服务 clear
  password: <secret>    # 来自同层加密文件
  port: 3306
endpoints: [c.internal] # 数组直接替换，不追加
log:
  level: debug          # 对象按字段合并，覆盖了项目公共的 info
replicas: 2             # 继承项目公共
```

</details>

### 可选的 JSON Schema 校验

想对某个服务的配置做格式约束（比如端口必须大于 0、某个字段必填），可以在 `<服务>/clear/` 下放一个同名的 `<配置名>.schema.json`：
- 放在 `clear` 里的一份 Schema，会自动校验该服务**所有颜色**的同名配置；
- 完全离线校验：如果 Schema 里用 `$ref` 引用了其他文件，只能引用本项目根目录以内的本地文件，禁止访问网络地址或跳出项目目录；
- 校验失败时只会告诉你哪个字段、违反了哪条规则，绝不会把真实配置值打印出来。

---

## 密码怎么管（SOPS + age）

Git 里不能明文存密码，我们用 **SOPS + age** 对 `*.secrets.sops.yaml` 按字段值加密（键名保留明文，方便 Git review，同时支持多人协作）。关于这两个工具的原理、多人怎么协同解密以及为什么选这套方案，见 [docs/secrets-sops-age.md](docs/secrets-sops-age.md)。

### 1. 生成私钥和日常使用

```bash
# 1) 安装工具（macOS 示例；Linux 可用包管理器或 GitHub Releases）
brew install age sops

# 2) 在项目目录之外生成自己的私钥，收紧权限
mkdir -p ~/.config/sops/age && chmod 700 ~/.config/sops/age
age-keygen -o ~/.config/sops/age/keys.txt && chmod 600 ~/.config/sops/age/keys.txt

# 以后想重新查看自己的公钥（age1 开头）
age-keygen -y ~/.config/sops/age/keys.txt
```

在配置仓库根目录放一个 `.sops.yaml`，把允许解密的人员**公钥**填进去（公钥和 `.sops.yaml` 可以放心提交到 Git）：

```yaml
creation_rules:
  # 规则从上往下匹配，越具体的放越前面
  # 注意：path_regex 是正则表达式，\. 用来匹配真正的小数点，不要套双引号
  - path_regex: ^prod/.*\.secrets\.sops\.yaml$
    # 多个公钥用英文逗号隔开（公钥多时也可以用 YAML 的 >- 换行写）
    age: age1<核心发布者公钥>,age1<离线恢复公钥>
  - path_regex: \.secrets\.sops\.yaml$
    age: age1<开发者A公钥>,age1<开发者B公钥>
```

日常加解密和配合 `configctl` 使用（建议显式设置 `SOPS_AGE_KEY_FILE`，省得 macOS 和 Linux 默认查找目录不一致）：

```bash
export SOPS_AGE_KEY_FILE=~/.config/sops/age/keys.txt

# 加密新建的密码文件
sops -e -i prod/china/acme/account/user/clear/application.secrets.sops.yaml

# 直接打开编辑已加密的文件（保存关闭后自动重新加密）
sops prod/china/acme/account/user/clear/application.secrets.sops.yaml

# configctl 会自动读取当前环境的 SOPS_AGE_KEY_FILE 或 SOPS_AGE_KEY
configctl validate --root ... --env prod ...
```

### 2. 还没接 CI 之前，私钥怎么管

记住一条铁律：**不要大家共用一把私钥**。SOPS 支持给同一个文件配多个公钥，每人管好自己的私钥就行：

1. **一人一把私钥，绝不外传**：需要操作密文的同事各自在自己电脑上 `age-keygen`，只把公钥提 PR 写进 `.sops.yaml`；以后加人或踢人时，改完 `.sops.yaml` 让任意一位有权限的同事跑一次 `sops updatekeys <密文文件>` 并提交即可（人离职或私钥怀疑泄露时，记得顺手换掉文件里的真实密码）。
2. **测试和生产分开配公钥**：用 `.sops.yaml` 里的 `path_regex` 把 `dev/` 和 `prod/` 隔开，普通研发能改测试环境密码，但解不开生产密文。
3. **管好本机私钥 + 留一把应急恢复私钥**：
   - 私钥放在配置仓库外（权限 `0600`），电脑开全盘加密（macOS FileVault / Linux LUKS）；
   - 配置仓库的 `.gitignore` 里加上 `keys.txt`、`*.agekey`，防手滑提交；
   - 专门生成一把**应急恢复私钥**：公钥写进 `prod` 规则里，私钥存进团队密码管理器（如 1Password / Bitwarden），平时电脑里不放，防止万一发布者电脑坏了没人能解开历史密文；真需要应急时通过 `SOPS_AGE_KEY` 环境变量临时传入。
4. **以后接 CI 时怎么切**：给 CI 单独生成一对 age 密钥，公钥加进 `.sops.yaml` 跑一次 `sops updatekeys`，私钥存进 CI 平台的加密 Secret；跑顺之后把个人公钥从 `prod` 规则里删掉，只留「CI 公钥 + 应急恢复公钥」就收口完成了。

> `configctl` 全程只在内存里解密密码，不写临时文件、不打日志；`render` 永远自动打码，报错信息里也不会带出任何配置值。

---

## 发到 etcd 后长什么样 & 运维注意事项

### etcd 里的三类键（协议 v1）

具体字段格式和以后升 `v2` 的兼容规则见 [docs/protocol-v1.md](docs/protocol-v1.md)，Go 代码见 [`protocol/v1`](protocol/v1)。

```text
/configctl/v1/{env}/{cluster}/{company}/{project}/active
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/manifest
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/{service}/{color}/{namespace}
```

- `active`：只存当前正在生效的版本号（Git commit ID）；
- `manifest`：记录这个版本里有哪些文件、各自的大小和 SHA-256 校验和；
- 具体配置键：存合并好的最终 JSON（含已解密的密码）。

**发布为什么安全？**
1. 先把整个项目的新配置和清单全部写进新版本目录（这时 `active` 还没动，线上服务完全不受影响）；
2. 写完后会从 etcd 回读核对一遍所有文件的大小和 SHA-256；
3. 最后一步才用 CAS 事务改 `active`——如果发布中途有人抢先发了别的版本，会直接报错提醒你基于最新状态重试；同一个版本号因为网络抖动重跑发布是幂等的，不会冲突，也不会覆盖已有历史版本。

### 权限和存储提醒

- **网络与账号**：etcd 只在内网通过 mTLS 访问；发布账号给项目前缀 `/configctl/v1/{env}/{cluster}/{company}/{project}/` 写权限，业务服务账号给同一前缀只读权限（SOPS 私钥、发布账号、业务只读账号三者分开）。
- **同项目互信**：受限于 etcd 静态前缀授权方式，运行时只读权限最小只能控到项目级——同一个项目里的服务在技术上能读到本项目其他服务的配置，这是第一版已知并接受的边界。
- **磁盘空间与单文件上限**：历史版本默认不自动删除（方便随时秒级回滚），所以 etcd 占用会随发布次数增长，记得按「单次发布配置总量 × 保留次数」估好配额并定期做 compaction 和碎片整理；单份配置受 etcd 1.5MB 请求上限限制，`configctl` 本地会在 1,500,000 字节处提前拦截，超了就拆分 namespace。

### 以后怎么接 CI

不挑具体 CI 平台（GitHub Actions / GitLab CI / Jenkins 都一样），流水线按顺序做 4 件事就行：
1. 拉取触发发布的那个 Git commit；
2. 从 CI Secret 注入 `SOPS_AGE_KEY`、`ETCD_USERNAME`、`ETCD_PASSWORD` 和 mTLS 证书；
3. 先跑 `configctl validate`（不通过就直接失败，绝不碰 etcd）；
4. 再跑 `configctl publish --release-id <完整commit-sha>`（任何失败都不会改当前的 `active`）。

---

## 本地开发与测试

```text
configctl/
├── cmd/configctl/          # 程序入口
├── protocol/v1/            # 公开、纯标准库的 v1 分发协议包
├── internal/
│   ├── cli/                # 子命令解析、参数检查与 etcd 客户端构建
│   ├── compiler/           # 目录扫描、YAML 加载、SOPS 解密、合并、脱敏预览、Schema 校验
│   └── publisher/          # etcd 写入、回读核对与版本切换/回滚
└── docs/
    ├── protocol-v1.md      # v1 协议详细规范
    └── secrets-sops-age.md # SOPS + age 原理与选型说明
```

跑全量测试（测试自带嵌入式 etcd 和模拟解密器，不需要装 `sops` 也不用连外部集群）：

```bash
go test -race -count=1 ./... -v
```

## 许可证

[MIT License](LICENSE)
