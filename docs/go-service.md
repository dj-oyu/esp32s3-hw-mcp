# SBC常駐用Goサーバー

GitHub ReleasesのLinux ARM64バイナリを使うか、Go 1.25以降でビルドします。

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o esp32s3-hw-mcp-linux-arm64 .
./esp32s3-hw-mcp-linux-arm64 --list
```

Goバイナリを既存のmcp-node-agentのstdioサーバーに指定できます。バイナリは18ツールと5リソース、命令・レジスタの索引、既存のS3実測データを同梱します。TRM検索には従来の `ESP32S3_CORPUS_DIR/trm-s3/pages.jsonl` を使います。アセンブリ照合は既存のXtensa binutilsを使います。`XTENSA_TOOLCHAIN_DIR` と `XTENSA_TOOL_PREFIX` を引き継げます。

ツール呼び出しとリソースの読み取りが30秒間なければ、復元可能な索引と未使用ヒープをOSに返します。接続とツールの登録は保持され、次の要求が来たときに必要なデータを読み直します。Gatewayのpingや一覧取得はアイドル時間を延長しません。`ESP32S3_IDLE_AFTER` に `1m` などを指定して変更でき、`0` で無効にできます。

Go版は常駐実行時のPython依存を外すための配布形態です。`--fetch-corpus`、`--fetch-toolchain`、`ESP32S3_DATA_DIR` による抽出データ差し替えは既存のPythonエントリーポイントを利用します。Go版の `check_asm` は命令、ラベル、制限付きの基本ディレクティブを受け付けます。

## 検証

```sh
uv run --project . python tools/build_go_reference.py --check
go test ./...
go build -o ./dist/esp32s3-hw-mcp .
ESP32S3_SERVER_CMD="$PWD/dist/esp32s3-hw-mcp" uv run --project . python tools/test_mcp_server.py
```

命令表や実測データを更新した場合は、`tools/build_go_reference.py` でGo版の派生データを再生成してください。TRM本文とPDFは配布物に含まれません。
