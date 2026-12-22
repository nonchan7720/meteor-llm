# アーキテクチャ

軽量 DDD のレイヤードアーキテクチャで、すべて `pkg/` 配下にあります。依存の向きは `.depgraph.yml` で定義し、depgraph が違反を検出します。

| レイヤ | パッケージ | 内容 |
| --- | --- | --- |
| domain | `pkg/domain/{hook,guardrail,callback,apiformat,llm,translate,apikey,cost,spend,decisions}` | フックとガードレール・コールバックの I/F、StandardLoggingPayload、API 形式の変換、デプロイメント、仮想キーとそのリポジトリ I/F、コスト計算、コストキーの集計と上限、System One の検証と応答の正規化（`decisions`）と LocalJev のエンジン（`decisions/localjev`）。フレームワークに依存しない |
| usecase | `pkg/usecase/{proxy,applyguardrail,auth,keyadmin,costadmin}` | プロキシの処理の流れ、apply_guardrail、認証、キー管理、コスト上限の管理 |
| infrastructure | `pkg/infrastructure/{config,factory,upstream,awsconfig,keystore,spendqueue,slowkey,logseal,librarylog,guardrail/bedrock,callback/*}` | 設定の読み込み、プロバイダへの HTTP、仮想キーとコストの DB（ent。生成コードは `keystore/ent`、`go generate ./pkg/infrastructure/keystore/...`）、集計のキュー（Redis / SQS / SNS / Kafka）、暗号の鍵の導出（`slowkey`）と標準出力の暗号化（`logseal`、`librarylog`）、Bedrock、各コールバック |
| presentation | `pkg/presentation/{handler,apierror}` | net/http のハンドラとエラー形式 |
| composition | `pkg/presentation/cli`、`cmd/meteor-llm` | cobra のコマンドと依存の組み立て |
| shared | `pkg/shared/{sse,ids,registry,safego}` | どのレイヤからも使う小さな部品。goroutine は `go` 文ではなく `safego.Go`（`WaitGroup` や `AfterFunc` に渡す関数は `safego.Guarded`）で始めます。panic の値を Go のランタイムが標準エラーにそのまま書くのを防ぐためで、テストが確かめます |
