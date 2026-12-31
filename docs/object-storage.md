# 对象存储 — Wasabi Bucket 浏览

管理员可以在控制台配置 Wasabi bucket，按目录浏览文件，查看对象信息、预览文本和图片，并下载。整个功能只读：代码中没有上传、修改或删除对象的调用。

页面位于 `/object-storage`，接口为 `ObjectStorageService`，仅限 `admin`。

## 准备 Key

建议在 Wasabi 创建只读子用户，为它生成独立的 Access Key。只需要目标 bucket 的两个权限：

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "s3:ListBucket", "Resource": "arn:aws:s3:::my-bucket" },
    { "Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::my-bucket/*" }
  ]
}
```

## 配置字段

保存在 MongoDB `object_storage_buckets`，每条记录对应一个 bucket：

| 字段 | 说明 |
| --- | --- |
| `id` | `osb_` 前缀，唯一索引 `uniq_id` |
| `name` | 展示名称，唯一索引 `uniq_name` |
| `provider` | 固定为 `wasabi` |
| `region` | 例如 `ap-northeast-1`。请求地址固定为 `https://s3.<region>.wasabisys.com`，不能自定义 |
| `bucket` | bucket 名称 |
| `root_prefix` | 可选。设置后只能读取该前缀下的对象；保存时去掉开头的 `/`，并补上结尾的 `/` |
| `access_key_id` | 会在页面显示，用于和 Wasabi 控制台对照 |
| `secret_access_key` | 明文保存（[ADR-0001](./adr/0001-plaintext-secrets-in-mongodb.md)），不出现在接口响应、日志、审计和配置导出中 |
| `credentials_verified_at` | 最近一次校验成功的时间 |
| `created_at` / `updated_at` | 索引 `created_at_desc` |

保存规则：

- 新增，或修改了名称以外的字段时，先用提交的 Key 列一次目录。失败则不保存，原配置继续有效。
- 只改名称时不访问 Wasabi，也不重新校验 Key。
- 更新时必须带上读取到的 `updated_at`。配置在此期间被改过，或没有带这个值时，返回 `aborted` 且不保存，避免覆盖别人刚轮换的 Key 或刚收窄的根前缀。控制台会自动带上；出现冲突时，重新打开编辑窗口即可看到最新配置。
- 更新时 Secret 留空表示沿用已保存的值；更换 Access Key ID 时必须同时填写 Secret。
- Key 在每次请求时从 MongoDB 读取，轮换后立即生效，不需要重启。

## 浏览与预览

| 操作 | 行为 |
| --- | --- |
| 目录列表 | 按 `/` 分层，每页 100 条（接口最多 1000），按名称排序 |
| 过滤 | 匹配当前目录中名称的开头。S3 不支持按内容或名称中间的文字搜索 |
| 文本预览 | 读取前 256 KiB，按 UTF-8 显示。类型不明的文件可以手动按文本查看；二进制内容不返回 |
| 图片预览 | PNG、JPEG、GIF、WebP、AVIF、BMP、ICO，最大 20 MiB |
| 下载 | 始终保存为文件，不在浏览器中打开 |

- HTML 和 SVG 只显示源码。对象内容不会以自身类型从 FishOps 域名返回，因此文件中的脚本无法读取控制台的登录凭据。
- 图片和下载使用 presigned URL，由浏览器直接访问 Wasabi，5 分钟后失效。**有效期内，拿到链接的人都能读取该对象**，不要转发。
- 路径中含有 `.` 或 `..` 段的对象不能打开。
- 对象路径和 metadata 中不是 UTF-8 的字节显示为 `�`。路径含有这种字节的对象会列出，但不能打开。
- 带 `Content-Encoding` 的压缩文件不预览，需下载查看。
- 每次请求超时 15 秒，失败后最多重试 1 次。
- 预览和下载会计入 Wasabi 的出口流量，参见其[合理使用政策](https://wasabi.com/pricing/faq)。

## 审计

所有调用都写入审计日志，`resource_type` 为 `object_storage`，`resource_id` 为配置 ID。查看和预览的动作为 `read`，签发链接的动作为 `presign`。`metadata` 记录 `bucket`，以及读取操作的 `prefix`、`object_key`、`disposition`，或配置操作的 `credentials_rotated`。不记录 presigned URL。

读取记录中的 `bucket` 是当时实际读取的 bucket 名称，配置之后被修改或删除，仍能看出对象来自哪里。

审计只能说明签发过链接，不能说明链接是否被使用。

## 常见错误

| 提示 | 处理 |
| --- | --- |
| `Wasabi rejected the access key` | Key 或 Secret 错误，或已停用 |
| `the access key is not allowed to do this` | 子用户缺少 `s3:ListBucket` 或 `s3:GetObject` |
| `the bucket does not exist` | 核对 bucket 名称 |
| `the bucket is in a different region` | 核对区域 |
| `Wasabi is limiting requests` | 稍后重试 |
| `the bucket settings were changed in the meantime` | 配置刚被别人改过，重新打开编辑窗口后再保存 |
| `Wasabi could not be reached` | 检查服务端到 `s3.<region>.wasabisys.com:443` 的网络 |

凭据类错误返回 `failed_precondition`，而不是 `unauthenticated`，因为控制台会把后者当作登录过期并退出登录。

读取对象信息用的 HEAD 请求失败时，响应不带错误码。FishOps 会再用 GET 读取第一个字节，以区分 Key 无效、权限不足、bucket 不存在和限流。

日志中搜索 `object storage request failed`，可以看到失败分类、HTTP 状态码和 Wasabi 错误码。

## 测试

`go test ./...` 使用本地模拟的 S3 服务，不访问网络。另有一个只读的实测用例，默认跳过，可以用真实 bucket 核对列表、Range 读取、presigned 下载和错误分类：

```bash
read -rs FISHOPS_TEST_S3_SECRET_ACCESS_KEY && export FISHOPS_TEST_S3_SECRET_ACCESS_KEY
FISHOPS_TEST_S3_REGION=ap-northeast-1 \
FISHOPS_TEST_S3_BUCKET=my-bucket \
FISHOPS_TEST_S3_ACCESS_KEY_ID=... \
go test ./internal/objectstore -run TestLiveBucket -v -count=1
```

Bucket 中至少要有一个非空文件。设置 `FISHOPS_TEST_S3_ENDPOINT` 可以改为测试其他 S3 兼容服务。

## 不支持

上传、删除、改名、修改 bucket 设置、列出账号下的全部 bucket、对象历史版本、MCP 工具。`DataService` 配置导出不包含 bucket 配置。

## 回滚

回退代码即可。`object_storage_buckets` 会留在 MongoDB 中，不影响其他功能；不再使用时删除该集合，并在 Wasabi 停用对应的 Key。
