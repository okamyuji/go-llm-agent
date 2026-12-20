# 監査イベント送出が対応する Iggy のバージョン

監査イベントの送出先は Apache Iggy 0.10 以降のサーバーに限る。0.9 以前のサーバーでは topic を作れない。

## 決定

topic 作成（`POST /streams/{stream}/topics`）のボディは、0.10 の形で送る。

```json
{"name": "<run id>", "partitions_count": 1,
 "options": {"compression_algorithm": "none", "message_expiry": 7776000000000}}
```

0.10 は topic の設定を `options` の中だけで受け付ける。トップレベルの `compression_algorithm` は `invalid_command`（400）で拒否する。

## 理由

監査ビューアの agent-audit は Iggy SDK 0.12 を使い、サーバー 0.10 とだけ接続できる。送出側とビューアが同じサーバーを使うため、送出側も 0.10 に合わせる。0.8 と 0.10 の両方の形を試す分岐は持たない。

## 確認元

- iggy_common 0.12.0 の `src/http/topics/create_topic.rs` と `src/http/options.rs`
- `apache/iggy:0.10.0` のコンテナでの実測。`message_expiry` は JSON 数値で u64 の最大値まで受け付ける。`0` はサーバー既定、u64 の最大値は無期限として保存される
