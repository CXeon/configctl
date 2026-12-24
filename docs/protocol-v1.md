# configctl etcd 分发协议规范（v1）

本文档定义 `configctl` 发布器与所有运行时配置客户端（例如 `tiles/config/configctl` 或其他语言 SDK）之间在 etcd 上交互的 **v1 协议契约**。Go 参考实现位于公开、零外部依赖的 [`protocol/v1`](../protocol/v1) 包。

## 1. 键空间（Keyspace）

固定根前缀为 `/configctl/v1`，所有项目数据严格位于其下：

```text
/configctl/v1/{env}/{cluster}/{company}/{project}/active
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/manifest
/configctl/v1/{env}/{cluster}/{company}/{project}/releases/{release-id}/{service}/{color}/{namespace}
```

### 1.1 命名规则

- **作用域段**（`env`、`cluster`、`company`、`project`、`service`、`color`、`namespace`）：必须非空且匹配 `^[A-Za-z0-9][A-Za-z0-9._-]*$`（天然排除 `.`、`..` 与路径分隔符 `/`）。
- **客户端默认值**：`color` 默认 `"clear"`，`namespace` 默认 `"application"`。
- **`release-id`**：小写十六进制 Git Object ID，长度 40 位（SHA-1）或 64 位（SHA-256），匹配 `^[0-9a-f]{40}([0-9a-f]{24})?$`。

## 2. 三类键的数据格式

### 2.1 `active`
- 值：原始 `release-id` 文本（无引号、无换行、无 JSON 包装），例如 `4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f`。
- 语义：项目级原子激活指针。修改 `active` 一次切换即对该项目全部服务、颜色和 namespace 同时生效。

### 2.2 `releases/{release-id}/manifest`
- 值：单个紧凑 JSON 对象（不含尾随 token），最大 `1,500,000` 字节：

```json
{
  "schemaVersion": 1,
  "releaseId": "4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f",
  "sourceCommit": "4f8a9c0d3b7e2f6a1d5c9b0e8a4f2d6c0b9e8a3f",
  "scope": {"env": "prod", "cluster": "china", "company": "acme", "project": "account"},
  "createdAt": "2026-10-16T09:30:00Z",
  "entries": [
    {
      "service": "user",
      "color": "clear",
      "namespace": "application",
      "sha256": "3e7a1d5f9c2b8e4a6d0c7f3b5e9a1d7c4f6b2e8a0d5c3f7b9e1a5d4c8f2b6e0a",
      "size": 120
    }
  ]
}
```

校验约束：
- `schemaVersion` 必须等于 `1`；
- `releaseId` 合法且 `sourceCommit == releaseId`；
- `scope` 合法且与所在路径的项目作用域一致；
- `entries` 非空、无重复 `(service, color, namespace)`、按 `(service, color, namespace)` 字典序严格递增；
- 每个条目的 `sha256` 为 64 位小写 hex，`size > 0` 且等于对应配置键值的字节长度。

### 2.3 `releases/{release-id}/{service}/{color}/{namespace}`
- 值：单个确定性 JSON 对象（根节点必须是 JSON object，不允许数组、标量或尾随数据），键按字典序编码，大小不得超过 `1,500,000` 字节（留出低于 etcd 默认 1.5 MiB 请求上限的帧开销余量）。
- 内容为合并后的最终有效配置（含发布期已解密的密钥），运行时客户端不再执行任何分层合并或解密。

## 3. 发布端契约（Publisher）

1. **不可变写一次（Write-Once）**：`releases/{release-id}/...` 下所有键仅在不存在时写入；若配置键已存在，字节必须完全一致，若 manifest 已存在，除 `createdAt` 外的全部发布内容必须一致，否则以冲突中止，绝不覆盖已有数据。
2. **先全量落库与回读校验，后切换 `active`**：全部条目与 manifest 写入并回读验证 `releaseId`、`scope`、`size`、`sha256` 无误后，再通过 etcd compare-and-swap（比对发布前捕获的 `active` 修改版本或不存在状态）原子更新 `active`。
3. **回滚不重写数据**：回滚只校验目标 release 的 manifest 与全部条目完整性，再通过同样的 CAS 切换 `active`。

## 4. 客户端契约（Runtime Client）

1. **只读三步**：`GET active` → `GET releases/{release-id}/{service}/{color}/{namespace}` → `WATCH active`。运行时不访问 Git、不解密 SOPS、不读 `manifest`。
2. **错误隔离**：认证/权限错误、作用域错误或当前 release 缺少自身配置键时必须 fail-closed（直接报错，不以空配置或过期缓存启动）。
3. **压缩恢复**：watch 断开、报错或 etcd revision 被压缩时，保留内存当前有效快照，以全量重读 `active` + 自身配置键收敛到最新状态。
4. **安全脱敏**：客户端日志、错误文本与变更事件不得输出配置明文值（包括未通过格式校验的非法 `active` 值）。

## 5. 版本演进与兼容性策略

- `v1` 协议内禁止破坏现有读写端兼容性的字段删改或键路径调整；只允许向后兼容的增量演进（例如客户端忽略 JSON 中未识别的元数据字段）。
- 如未来出现破坏性变更（例如调整键空间层级、引入独立加密信封或更改 `active` 载荷格式），必须新增独立协议版本 **`protocol/v2`** 与根前缀 **`/configctl/v2`**，允许发布器双写与客户端灰度平滑迁移，不在 `/configctl/v1` 上做原地破坏。
