# Supplement: `mcp-gateway` 配下での常駐運用ガイド

> **対象読者**: 本ドキュメントは、`esp32s3-hw-mcp` を [`mcp-gateway`](https://github.com/dj-oyu/mcp-gateway) 配下のバックエンドとして常駐マウントし、リモート AI エージェントから OAuth 2.1 + `/mcp` VFS（`mcp_exec`）経由で運用したい人向けの補足資料です。
> ローカルの Claude Code / Gemini CLI 等から `uvx` で直接 stdio 接続する通常利用には本手順は不要です。

## 1. 概要

`esp32s3-hw-mcp` は stdio トランスポートの MCP サーバーですが、`mcp-gateway` の静的ローカル stdio マウント機能（`GW_STDIO_SERVERS`）を使うことで、24/365 稼働の Linux ホスト／SBC 上に常駐させ、リモート端末から HTTPS（OAuth 2.1）経由で安全に利用できます。

- `mcp-gateway` が `esp32s3-hw-mcp` を子プロセスとして起動し、内部 `jsonrpc.id` の差し替えによって並列呼び出しをデマルチプレクスします。
- 静的マウントされたサーバーは TTL 期限切れの対象にならず、常時オンラインを維持します。
- 他のリモート MCP ワーカーとツール名が衝突した場合のみ、`/mcp/tools/esp32s3-hw:<tool>` へ自動的に名前修飾されます。

## 2. ホスト側の事前準備

### 2.1 `uv` / `uvx` のウォームアップ

初回起動時は `uvx` がリポジトリのビルドと依存パッケージ取得を行うため数秒〜十数秒かかります。`mcp-gateway` の起動前に一度手動で実行してキャッシュを温めておくと、起動直後のプローブタイムアウトを防げます。

```bash
uvx --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --list
```

### 2.2 任意データの事前取得（フル 18 ツールを使う場合）

本文検索（`search_manual` / `get_page`）やアセンブラ照合（`check_asm` 等）も有効にする場合は、`mcp-gateway` を実行するユーザーで事前に以下を実行しておきます。

```bash
uvx --with 'pymupdf<2' --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --fetch-corpus
uvx --from git+https://github.com/dj-oyu/esp32s3-hw-mcp esp32s3-hw-mcp --fetch-toolchain
```

## 3. `mcp-gateway` 側の設定

### 3.1 環境変数（例: `/etc/mcp-gateway/gateway.env`）

`GW_STDIO_SERVERS` に `esp32s3-hw` エントリを追加します。あわせて `uvx` 起動の余裕を持たせるため `GW_PROBE_TIMEOUT_SEC` を `15` 以上にしておくことを推奨します。

```dotenv
GW_PROBE_TIMEOUT_SEC=15
GW_STDIO_SERVERS=[{"name":"esp32s3-hw","command":"uvx","args":["--from","git+https://github.com/dj-oyu/esp32s3-hw-mcp","esp32s3-hw-mcp"]}]
```

### 3.2 `systemd` ユニット利用時の注意点

`mcp-gateway` をハードニング付きの `systemd` サービスとして稼働させる場合、`uvx` が動作するために以下 2 点の設定が必要です。

1. **`PATH` に `~/.local/bin` を含める**: `systemd` の既定 `PATH` にはユーザー領域の `uvx` が含まれないため、`Environment="PATH=/home/<user>/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"` および `Environment="HOME=/home/<user>"` を指定します。
2. **`ProtectHome=read-only` 時の書き込み許可**: `uvx` と `esp32s3-hw-mcp` は `~/.cache`（`uv` / コーパス）および `~/.local/share/uv` へアクセスするため、`ReadWritePaths` にこれらを追加します。

```ini
[Service]
User=<user>
Group=<user>
Environment="HOME=/home/<user>"
Environment="PATH=/home/<user>/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=/var/lib/mcp-gateway /home/<user>/.cache /home/<user>/.local/share/uv
```

## 4. 稼働確認と利用例

### 4.1 マウント状態の確認（Internal API）

`mcp-gateway` 再起動後、Tailnet 内部の `/internal/status` で `esp32s3-hw` が `Online`（18 ツール）になっていることを確認します。

```bash
curl -fsS -H "Authorization: Bearer <GW_INTERNAL_TOKEN>" \
  http://<gateway-tailnet-ip>:<internal-port>/internal/status
```

### 4.2 クライアントからの利用例（`mcp_exec`）

外部 MCP クライアントが `mcp-gateway`（`https://<gateway-host>.<tailnet>.ts.net/mcp`）へ接続したあとは、単一ツール `mcp_exec` 経由で通常の `/mcp` VFS コマンドとして発見・実行できます。

```text
# ツール一覧の確認
ls /mcp/servers/esp32s3-hw/tools

# PIE 命令に関するツールを検索
grep -i -r pie /mcp/tools

# ツールスキーマの確認
/mcp/tools/get_instruction --help

# ツール実行
/mcp/tools/get_instruction --json '{"mnemonic": "EE.VLD.128.IP"}'
```
