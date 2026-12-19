---
name: add-provider
description: meteor-llm に LLM プロバイダー（Azure OpenAI・Bedrock のような上流）を追加・保守するときの手順書。追加時のタスク一覧、テストの方針（モックで足りるもの・LiteLLM 自身から期待値を作るもの・実機テストの扱い）、実装の根拠にするドキュメントとソースの場所、上流の API やモデルが変わったときの追従手順をまとめる。「プロバイダーを追加して」「○○ に対応して」「LiteLLM を上げて」「上流の仕様が変わった」などで使う。
---

# プロバイダーの追加と保守

meteor-llm は LiteLLM proxy の Go への移植です。**正解は常に LiteLLM の挙動**で、どのプロバイダーも
「LiteLLM が上流に送るもの・クライアントに返すもの」と同じになることを目標にします。仕様書から
自分で組み立てるのではなく、LiteLLM のコードを読み、LiteLLM 自身を動かして期待値を作り、それに合わせます。
上流の公式ドキュメントは「LiteLLM がなぜそうしているか」の裏付けと、LiteLLM にない部分の判断に使います。

基準の LiteLLM は `pkg/domain/cost/testdata/gen/litellm.env` の `LITELLM_VERSION` と、
`test/compat/harness_test.go` の `defaultImage`（digest 固定）です。期待値の生成スクリプトはすべて同じ digest を使います。

## 0. 先に決めること（ユーザーに確認する）

- 上流への送り方: このリポジトリは **プロバイダーの SDK を使わず素の HTTP** で送ります（ボディをそのまま
  通せる・LiteLLM と同じ URL/ヘッダを再現できる・依存を増やさないため）。SDK を使うのは認証だけ
  （Bedrock の SigV4 は AWS SDK v2、Azure の Entra ID トークンは `azidentity`）。
- クライアントの API ごとの経路: Responses API / Messages API がそれぞれ上流のどの API に行くか。
  LiteLLM の経路（例: Azure の `/v1/messages` は Chat Completions 経由、Bedrock の Claude は InvokeModel）に合わせ、
  LiteLLM と違う経路を選べるようにするなら config で切り替える（例: Azure の `messages_api`）。
- 実機テストができるか（無料キー・エミュレータの有無）。できなければ下の「テスト」の方針で代える。

## 1. タスク一覧（Azure OpenAI での実例つき）

| # | やること | 主なファイル（Azure の例） |
| --- | --- | --- |
| 1 | `llm.Provider` と経路を追加（`Deployment.API(ct)` がクライアントの API ごとに上流の API を返す。設定項目は `llm.Deployment` に構造体で持つ） | `pkg/domain/llm/llm.go`（`ProviderAzure`・`ProviderAzureChat`・`llm.Azure`・`AzureDeploymentName`） |
| 2 | エラーの LiteLLM 例外クラス（ステータスと本文からの判定） | `pkg/domain/llm/errorclass.go`、golden `pkg/domain/llm/testdata/azure_errors.json` |
| 3 | 設定の読み込み（LiteLLM と同じキー名・環境変数のフォールバック・起動時エラー） | `pkg/infrastructure/config/config.go`（`api_version`・`azure_ad_token`・`tenant_id`…・`messages_api`、`AZURE_*`） |
| 4 | 上流の URL と認証 | `pkg/infrastructure/upstream/azure.go`（`AzureURL`・`AzureChatURL`・`azureAuth`・`azureChatAuth`・トークンのキャッシュ）、`upstream.go` の `Send` |
| 5 | リクエスト/レスポンス/ストリーム/エラーの変換（LiteLLM の transformation の移植。変換が要らない経路でも上流が拒否するものの除去は要る） | `pkg/domain/translate/azurechat`（Chat Completions）、`azureresponses`（Responses API で外すもの）、`messageschat`（Messages → Chat アダプタの Azure 分岐） |
| 6 | proxy の bridge 登録（`bridges[callType][provider]`。デプロイメントの設定で変換が変わるなら `bind`、価格に使うモデル名は `answeredModel`、ログの api_base は `logsAPIBase`） | `pkg/usecase/proxy/bridge.go`、`bridge_azure_chat.go`、`create.go`（`upstreamBody`） |
| 7 | コストマップの行（`litellm_provider` の追加）と価格に使うモデル名 | `pkg/domain/cost/testdata/gen/costmap.py` の `PROVIDERS`、`costmap.go` の `providerRows`、`mise run gen:cost` |
| 8 | 単体テスト・golden テスト・proxy 経由の e2e テスト | 下の「テスト」 |
| 9 | compat ケース（LiteLLM のコンテナとの突き合わせ）と既知の差分 | `test/compat/azure_test.go`、`harness_test.go`（model_list）、`known_test.go` |
| 10 | ドキュメント | `docs/<プロバイダー>.md`（`docs/azure.md` など。送り先・認証・エラー・対応していないもの・LiteLLM との違い）と `README.md` の特徴・ドキュメント一覧、`docs/configuration.md`（`model_list` の接頭辞・API キーの環境変数）、`docs/cost.md`（コストマップのプロバイダー）、`config.example.yaml`（`TestExampleConfig` が読む）、各パッケージの doc（移植元と移植していないもの） |
| 11 | CI | `go mod tidy`、`mise run ci`（lint・`licenses` で `THIRD_PARTY_NOTICES.md` 更新） |

細かい注意:
- 移植したコードのコメントには **移植元の関数名とファイル**（`litellm/llms/azure/common_utils.py` の `get_azure_openai_client` など）を書く。
- LiteLLM が拒否するリクエストは LiteLLM と同じステータスと例外クラスで拒否する（文面はこのリポジトリの言い回しでよい。
  golden の `*.golden.json` に文面を固定する）。`drop_params` で外せるものは外せるようにする。
- 移植しないもの・近似したものはパッケージ doc の「Not ported」と `docs/<プロバイダー>.md` の「LiteLLM との違い」に必ず書く。

## 2. テストの方針

### 2.1 期待値は LiteLLM 自身から作る（golden）

一番大事なテストです。LiteLLM の公式イメージ（digest 固定）の中で LiteLLM を **オフライン**で動かし、
上流の代わりに localhost の記録サーバーへ送らせて、「送ったもの（パス・クエリ・ヘッダ・ボディ）」と
「返したもの（応答・ストリーム・エラー）」を JSON に書き出します。Go のテストはそれと突き合わせます。

```bash
docker run --rm --network none --user "$(id -u):$(id -g)" -e PYTHONDONTWRITEBYTECODE=1 \
  -e LITELLM_LOCAL_MODEL_COST_MAP=True -e LITELLM_LOG=ERROR \
  -v "$PWD/pkg/domain/translate/azurechat:/pkg" \
  -v "$PWD/pkg/domain/translate/messageschat/testdata:/msg:ro" --entrypoint python \
  ghcr.io/berriai/litellm@sha256:<test/compat/harness_test.go の digest> \
  /pkg/testdata/gen/gen.py /pkg /msg/azure_requests.json
```

- 生成スクリプトは各パッケージの `testdata/gen/` に置き、docstring に実行コマンドを書く
  （例: `pkg/domain/translate/azurechat/testdata/gen/gen.py`、`pkg/infrastructure/upstream/testdata/gen/azure.py`）。
- ケースは「パラメータ × モデルの系統 × api-version × 認証方式」の組み合わせで機械的に作る
  （`cases.py`）。手で期待値を書かない。
- 期待値に含めるもの: URL（ベース URL の形ごと）、認証ヘッダ（キーのみ・トークンのみ・両方）、ボディ、
  応答の変換、ストリームのチャンク、上流エラーの例外クラスと文面、拒否するリクエストのステータスとクラス。
- **モデルごとの能力表**（推論できるか・`reasoning_effort` の値・`temperature` を取るか…）は、LiteLLM の
  コストマップと `supports_*` 関数を同じイメージで評価して Go のテーブルに生成する
  （`azurechat/capabilities_gen.go`）。モデル名の判定を手書きしない。
- Python の挙動に依存するもの（正規表現の構文チェックなど）は、Python の判定結果のコーパスを作って突き合わせる
  （`azurechat/testdata/schemas.json` と `pkg/domain/translate/pyregex`）。Go で再現できない部分は
  テストに既知の例外として明記する。

### 2.2 モックで足りる範囲

- **上流は `httptest` のサーバー**で十分です。golden の「LiteLLM が送ったもの」と同じものが届くか、
  golden の「上流の応答」を返したときにクライアントに golden と同じものが返るかを見ます。
  - upstream パッケージ: URL と認証ヘッダ（`pkg/infrastructure/upstream/azure_chat_test.go`）。
  - proxy 経由の e2e: 本物の `upstream.Gateway` を通し、クライアントのリクエストから上流のリクエスト・
    クライアントへの応答まで一気に見る（`pkg/usecase/proxy/azure_chat_test.go` が `messages.json` を全件流す）。
- 認証の SDK（`azidentity`・AWS SDK）は **SDK 自体を本物のまま**使い、トークンのエンドポイントだけ
  `httptest` に向ける（`azure_internal_test.go` の `TestAzureClientSecretThroughTheSDK`）。資格情報は偽物。
- proxy の振る舞い（経路の切り替え・bridge の選択・drop_params）は `pkg/usecase/proxy` の偽ゲートウェイで十分。

### 2.3 SDK を使ったテスト

- **クライアント側の公式 SDK**（openai・anthropic の Python SDK）を proxy に向けるテストは `test/sdk` と
  `mise run test:compat` にあります。新しいプロバイダーのデプロイメントを compat の model_list に足せば、
  SDK からのリクエストもそのプロバイダーを通ります。
- **上流側の SDK** は使っていないので「SDK で上流に送るテスト」はありません。その代わり、LiteLLM が内部で
  使う openai SDK（Azure の `AzureOpenAI`/`OpenAI` クライアント）の挙動は golden に記録されています
  （URL の組み立て、`api-key` と Bearer の付け方など）。

### 2.4 LiteLLM との突き合わせ（compat）

`mise run test:compat`（Docker が必要。ネットワークは不要）は、LiteLLM のコンテナと meteor-llm を同じ偽の上流・
同じ設定で起動し、同じリクエストを両方に送って、応答・上流に届いたもの・コールバックのログを全項目比較します。

- `test/compat/<provider>_test.go` にケースを足し、`harness_test.go` の model_list にデプロイメントを足す。
- 差分は直すのが基本。直さない差分は `known_test.go` に **理由・パス・テスト名**を限定して登録する
  （「翻訳した呼び出しのログは送ったリクエストで記録する」など既存の方針に合わせる）。
  直った差分は harness が「もう違わない」と教えてくれるので消す。

### 2.5 実機テスト

- 無料で使える上流（freellmpool の無料モデル）とエミュレータ（Bedrock の MiniStack）があるものは
  `test/live` に足す（`mise run test:live` / `test:bedrock`）。
- **Azure OpenAI のように無料キーがなく、個人と組織でデプロイメントの形も違う上流は実機テストを置かない**。
  CI で回せず、誰かの環境でしか通らないテストは保守できないため。代わりに 2.1〜2.4 で
  「LiteLLM と同じものを送り、同じものを返す」ことを保証し、`docs/<プロバイダー>.md` にその旨を書く。

## 3. 根拠にするドキュメントとソース

- LiteLLM のソース（基準の版をイメージから取り出して読む）:
  `docker run --rm --entrypoint sh <image> -c 'cd /usr/lib/python3*/site-packages/litellm && tar c .' | tar x -C <作業用ディレクトリ>`
  （場所はイメージで確認）。主な場所:
  - 上流ごとの変換: `litellm/llms/<provider>/`（Azure は `llms/azure/azure.py`・`common_utils.py`・`chat/*.py`・
    `responses/transformation.py`・`exception_mapping.py`）
  - パラメータの検証と対応付け: `litellm/utils.py` の `get_optional_params`、`litellm/main.py` の `completion`
  - 例外の対応付け: `litellm/litellm_core_utils/exception_mapping_utils.py`
  - Messages API のアダプタ: `litellm/llms/anthropic/experimental_pass_through/adapters/`
  - コスト: `litellm/cost_calculator.py`、コストマップ `model_prices_and_context_window.json`
- LiteLLM のドキュメント: https://docs.litellm.ai/docs/providers （例: https://docs.litellm.ai/docs/providers/azure/ ）
- 上流の公式ドキュメント（Azure の例）:
  - https://learn.microsoft.com/azure/ai-foundry/openai/reference （Chat Completions の REST）
  - https://learn.microsoft.com/azure/ai-foundry/openai/how-to/responses （Responses API）
  - https://learn.microsoft.com/azure/ai-foundry/openai/api-version-lifecycle （api-version と v1 API）
  - https://learn.microsoft.com/azure/ai-foundry/openai/how-to/managed-identity （Entra ID 認証）
  - https://github.com/Azure/azure-rest-api-specs （OpenAPI 仕様。`specification/cognitiveservices/data-plane/AzureOpenAI/inference`）
- Bedrock: https://docs.aws.amazon.com/bedrock/latest/APIReference/ （InvokeModel・Converse）
- クライアント側の API: https://platform.openai.com/docs/api-reference/responses 、https://docs.anthropic.com/en/api/messages

実装コメントには移植元の関数名を、パッケージ doc とファイル先頭には上の URL のうち根拠にしたものを書く。

## 4. 上流の API やモデルが変わったときの追従

バージョンを固定するのは「再現できる基準を持つ」ためで、止めておくためではありません。基準を定期的に進め、
差分をテストで検出して直す、を繰り返します。

1. **モデルの追加・価格の変更**: `.github/workflows/cost-map.yml` が毎週 LiteLLM main のコストマップから
   `model_prices_gen.json` を作り直して PR を出す。新しいモデルの能力（推論・effort・temperature）は
   LiteLLM の版に紐づく能力表なので、2. で取り込む。デプロイメント名から分からないモデルは `base_model` で指定できる。
2. **LiteLLM の版を上げる**（上流 API の変更への追従はほぼこれ。LiteLLM が先に追従している）:
   1. `litellm.env` の `LITELLM_VERSION` と `test/compat/harness_test.go` の `defaultImage`、各 `testdata/gen/*.py` の digest を新しいものにする
      （`grep -rn "ghcr.io/berriai/litellm@sha256" .`）。
   2. すべての golden を再生成する（各 gen スクリプトの docstring のコマンド、`mise run gen:cost`）。
   3. `git diff` で golden の変化を読む。変化が LiteLLM の変更点（リリースノート・コミット）のどれかを確認する。
   4. `go test ./...` が通るまで移植コードを直す。`mise run test:compat` で全項目を突き合わせ、
      `known_test.go` の不要になった項目を消す。
3. **LiteLLM より先に上流が変わったとき**（LiteLLM が未対応・壊れている）: 上流の公式ドキュメントと
   OpenAPI 仕様を根拠に直し、LiteLLM と違う挙動になる部分を `docs/<プロバイダー>.md` の「LiteLLM との違い」と
   `known_test.go` に書く。golden は LiteLLM のままにし、追加のテストケースを Go 側に書く。
4. 実機テストがない上流でユーザーから不具合報告が来たら、リクエストとレスポンス（キーは伏せる）を
   golden のケースか compat のケースに落としてから直す。

補足: 上流の OpenAPI 仕様（Azure なら azure-rest-api-specs）を定期取得してリクエスト/レスポンスの形を
検査する契約テストは、実機テストの代わりの差分検知として有効だが、まだ入っていない。入れるなら
cost-map.yml と同じく週次のワークフローで、仕様のコミットを固定して差分があれば PR を出す形にする。
