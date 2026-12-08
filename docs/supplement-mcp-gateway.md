# Supplement: `mcp-gateway` 配下での運用ガイド（`mcp-node-agent` 経由）

> **対象読者**: 本ドキュメントは、`esp32s3-hw-mcp` を単独の stdio サーバーとして直接クライアントへ登録するのではなく、[`mcp-gateway`](https://github.com/dj-oyu/mcp-gateway) 配下の動的ディスカバリー対象として運用したい人向けの補足資料です。
> 通常の `uvx` 直接利用には不要であり、`esp32s3-hw-mcp` 本体の改変も一切不要です。

## 1. 責務の分担

- **`esp32s3-hw-mcp`（本リポジトリ）**: 純粋な stdio MCP サーバーとして動作（Gateway の存在を知らない）。
- **`mcp-node-agent`（ホスト常駐エージェント）**: 任意の Linux ホスト／SBC 等で `conf.d/*.json` をホットリロード監視し、`esp32s3-hw-mcp` を Streamable HTTP へ変換したうえで `mcp-gateway` へ Heartbeat（`POST /internal/register`）を送信する。設定ファイルを削除すれば即座に `DELETE` で登録解除し、子プロセスも停止する。
- **`mcp-gateway`（中央ゲートウェイ）**: OAuth 2.1 入口・`/mcp` VFS・動的カタログ保持のみを担い、子プロセスは一切 `exec` しない。

## 2. ホスト側の事前準備

`mcp-node-agent` を動かすホスト上で `uvx` キャッシュを事前に温めておくと、初回起動時のプローブタイムアウトを防げます。

```bash
uvx --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --list
```

フル 18 ツール（本文検索・アセンブラ照合）を使う場合は、同じユーザーで事前に取得しておきます。

```bash
uvx --with 'pymupdf<2' --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --fetch-corpus
uvx --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --fetch-toolchain
```

## 3. `mcp-node-agent` への登録（`conf.d/esp32s3-hw.json`）

`mcp-node-agent` の設定ディレクトリ（例: `/etc/mcp-node-agent/conf.d/`）に以下の 1 ファイルを配置します。Gateway URL や `GW_INTERNAL_TOKEN` は `mcp-node-agent` 本体が 1 か所で管理するため、ここには書く必要がありません。

```json
{
  "name": "esp32s3-hw",
  "enabled": true,
  "transport": "stdio",
  "command": "uvx",
  "args": ["--from", "git+https://github.com/dj-oyu/esp32s3-hw-mcp", "esp32s3-hw-mcp"],
  "ttl_sec": 30
}
```

- **追加**: このファイルを置くだけで、他の稼働中 MCP サーバーを止めずに数秒以内に自動起動・Heartbeat 登録されます。
- **一時無効化／削除**: `"enabled": false` にするかファイルを削除すると、即座に Gateway から `DELETE` されてアンマウントされ、子プロセスも停止します。

### `systemd` 運用時の注意点（`mcp-node-agent.service` 側）

`mcp-node-agent` をハードニング付き `systemd` で動かす場合、`uvx` 用に以下を許可しておきます。

- `Environment="HOME=/home/<user>"` および `Environment="PATH=/home/<user>/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"`
- `ProtectHome=read-only` 利用時は `ReadWritePaths=/home/<user>/.cache /home/<user>/.local/share/uv`

## 4. 稼働確認と利用例

`mcp-gateway` の Internal API で `esp32s3-hw` が `Online`（18 ツール）になっていれば成功です。

```bash
curl -fsS -H "Authorization: Bearer <GW_INTERNAL_TOKEN>" \
  http://<gateway-tailnet-ip>:<internal-port>/internal/status
```

外部 MCP クライアントからは、`mcp-gateway`（`https://<gateway-host>.<tailnet>.ts.net/mcp`）の単一ツール `mcp_exec` 経由で発見・実行できます。

```text
ls /mcp/servers/esp32s3-hw/tools
grep -i -r pie /mcp/tools
/mcp/tools/get_instruction --help
/mcp/tools/get_instruction --json '{"mnemonic": "EE.VLD.128.IP"}'
```
