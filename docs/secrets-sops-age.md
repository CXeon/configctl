# 为什么选择 SOPS + age 管理配置密钥

`configctl` 采用 GitOps 模式，所有配置以 Git 仓库为唯一源码。为了把数据库密码、API Token 等敏感配置安全地放进 Git，同时保持良好的评审与协作体验，第一版采用 **SOPS + age** 组合。

## 1. SOPS 和 age 分别是什么

- **[SOPS](https://github.com/getsops/sops)（Secrets OPerationS）**：CNCF 生态下广泛使用的结构化配置文件加密工具（原生支持 YAML、JSON、ENV 等）。
  - 核心特点是 **只加密字段值（value），保留键名（key）明文**——在 Git diff 和 Code Review 中能直接看到改了哪个配置项（如 `database.password`），但看不到真实明文。
  - 内部使用信封加密：先生成随机数据密钥（DEK）加密配置值，再用 `.sops.yaml` 中声明的一个或多个主密钥分别加密 DEK 并随文件保存，因此天然支持多人、多环境协作。
- **[age](https://github.com/FiloSottile/age)（Actually Good Encryption）**：现代、轻量的非对称文件加密工具（X25519 + ChaCha20-Poly1305），定位为 GPG 的现代化替代品。
  - 公私钥各是一行纯文本，**无密钥环（keyring）、无过期机制、无后台守护进程**，本机开发和 CI 注入都极简。

**两者分工**：SOPS 负责“YAML 按值加密、`.sops.yaml` 规则匹配与多公钥编排”，age 负责“底层公私钥加解密”。

## 2. 为什么选这套方案（横向对比）

| 备选方案 | 不作为首选的原因 | SOPS + age 的优势 |
|----------|------------------|-------------------|
| **git-crypt / 整文件加密** | 整文件变成不可读二进制，Git diff、冲突合并与 Code Review 全部失效 | 保留完整 YAML 结构与键名，天然契合 GitOps 评审 |
| **SOPS + GPG** | GPG 密钥环、trustdb、子密钥过期、`gpg-agent` 交互在本地和 CI 均容易踩坑 | age 零状态、单行密钥，通过环境变量即可无缝运行 |
| **Vault / 云厂商 KMS** | 需要额外部署高可用服务或强绑定特定云厂商 IAM，初期运维复杂度过高 | 零外部服务端依赖，纯离线可用；且 SOPS 未来可直接追加 KMS/Vault 作为加密后端，不锁死演进 |
| **K8s Sealed Secrets / External Secrets** | 强绑定 Kubernetes 生态，无法覆盖非 K8s 或混合部署场景 | 平台无关，任何环境统一一套工具链 |

## 3. 安全边界

- SOPS + age 解决的是 **Git 仓库静态存储不泄露明文** 的问题；
- 发布阶段 `configctl` 仅在内存中解密并写入 etcd，不落盘、不输出到日志或错误信息；
- 最终 etcd 与运行时业务进程中仍持有解密后的真实密钥，因此它**不替代**未来的 Vault 或云密钥管理系统。后续接入外部密钥管理系统时，配置值可改为密钥引用并由运行时独立组件解析，无需破坏现有 `v1` 分发协议。
