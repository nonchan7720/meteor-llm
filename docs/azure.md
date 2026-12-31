# Azure OpenAI

`azure/<デプロイメント名>` へは、LiteLLM と同じ経路で、素の HTTP で送ります（Microsoft Entra ID のトークンだけ Azure SDK の `azidentity` で取ります）。

| クライアントの API | 送り先 |
| --- | --- |
| Responses API（`/v1/responses`、保存した応答の取得・削除・キャンセル・`input_items`） | Azure の Responses API（OpenAI と同じくボディはそのまま。Azure が拒否するもの（入力アイテムの `status` など）だけ LiteLLM と同じく外します） |
| Chat Completions API（`/v1/chat/completions`） | Azure の Chat Completions（LiteLLM の Azure の Chat Completions 変換。`pkg/domain/translate/azurechat`）。応答・ストリーム・エラーは LiteLLM の proxy と同じ形で返します（[API 形式の相互変換](api-translation.md#chat-completions-api)） |
| Messages API（`/v1/messages`） | 既定は Azure の Chat Completions（LiteLLM の Messages → Chat Completions アダプタ → Azure の Chat Completions 変換。`pkg/domain/translate/messageschat` と `pkg/domain/translate/azurechat`）。`messages_api: responses` で Responses API（LiteLLM が OpenAI に使う Messages → Responses ブリッジ）に切り替えられます |

```yaml
model_list:
  - model_name: gpt-azure
    litellm_params:
      model: azure/my-gpt-4o-deployment      # Azure のデプロイメント名
      api_base: https://my-resource.openai.azure.com
      api_key: os.environ/AZURE_API_KEY
      api_version: 2025-04-01-preview        # 省略時は LiteLLM の既定
      # messages_api: responses              # /v1/messages を Responses API へ（既定 chat_completions）
    model_info:
      base_model: azure/gpt-4o               # デプロイメント名からモデルが分からないとき（パラメータの判定とコスト）
```

- 送り先: `api_base`（なければ `AZURE_API_BASE`）が必須です。Chat Completions は、`api_version` が日付の版なら `<api_base>/openai/deployments/<デプロイメント名>/chat/completions?api-version=<版>`、`preview` / `latest` / `v1`（と `none`、`/openai/v1` で終わる `api_base` で `api_version` なし、Foundry プロジェクトの v1）なら `<リソース>/openai/v1/chat/completions` です。`api_version` がなければ `AZURE_API_VERSION`、なければ `2025-02-01-preview`。Responses API は LiteLLM の `AzureOpenAIResponsesAPIConfig` と同じく、`responses_api_version`、v1 API（`preview`）への読み替え、`/openai/v1/responses` を決めます。
- 認証: `api_key`（なければ `AZURE_OPENAI_API_KEY`、`AZURE_API_KEY`）、`azure_ad_token`（`AZURE_AD_TOKEN`）、サービスプリンシパル（`tenant_id` / `client_id` / `client_secret`、`AZURE_TENANT_ID` などの環境変数）、`litellm_settings.enable_azure_ad_token_refresh: true` で `DefaultAzureCredential`（環境変数・ワークロード ID・マネージド ID・Azure CLI）。トークンのスコープは `azure_scope`（`AZURE_SCOPE`、既定 `https://cognitiveservices.azure.com/.default`）。ヘッダは LiteLLM が使う openai SDK のクライアントと同じです（日付の版の Chat Completions は `api-key` と Bearer、v1 API は Bearer、Responses API は `api-key`。`azure_ad_token` があれば日付の版では Bearer のトークン）。`extra_headers` の `api-key` はそのまま使います。Microsoft Entra ID がトークンを拒否したとき（AADSTS のコード）は LiteLLM と同じく 401 です。
- モデルの判定: Chat Completions のパラメータは、LiteLLM と同じく `base_model`（なければデプロイメント名）から o シリーズ（`o1`・`o3`・`o4`、`o_series/`）、GPT-5 の推論モデル（`gpt5_series/`）、それ以外を判定して変換します（`max_tokens` → `max_completion_tokens`、推論モデルの `temperature`、`reasoning_effort` の上限、api-version による `tool_choice` / `response_format` の可否など）。受け付けないパラメータは LiteLLM と同じく 400（`UnsupportedParamsError`）で、`drop_params` で外せます。`o_series/` と `gpt5_series/` は送るデプロイメント名からは外します。
- 応答・エラー: Chat Completions の応答（`content_filter_results`・`prompt_filter_results` を含む）とストリームは Messages API の形にして返します。エラーは LiteLLM の `_map_azure_exception` と同じクラスと文面（`litellm.BadRequestError: AzureException BadRequestError - ...`、コンテンツフィルタは `ContentPolicyViolationError`、`context_length_exceeded` は `ContextWindowExceededError`）です。Responses API のエラーは LiteLLM の proxy と同じく、ステータスを code に、Azure の code を `provider_specific_fields` にした OpenAI のエラーで返します。
- コスト: LiteLLM と同じく Azure が応答で名乗ったモデル（`gpt-4.1-2025-04-14` など）の `azure/` の行で計算します（`base_model` があればそちら）。ログの `api_base` は Chat Completions では `api_base` のまま（LiteLLM と同じ）です。
- LiteLLM との違い: `azure/responses/<デプロイメント>` の Messages API は Responses API へ送りますが、LiteLLM は Chat Completions 変換の後に Responses API へブリッジするため、上流に送るツールの `strict` などの細部と、ストリームの `message_delta` が少し違います。ほかの違いは `pkg/domain/translate/azurechat` のパッケージ文書にあります。
- Cohere と Mistral のモデル（LiteLLM のコスト表に載っている名前。`azure/mistral-large-latest`、`azure/command-a-03-2025` など）は、LiteLLM と同じく OpenAI のクライアントの形で送ります。Chat Completions は `<api_base>/chat/completions`、Responses API と Messages API は `<api_base>/responses` へ、`Authorization: Bearer <api_key>` で送り、モデル名は `azure/` を付けたままです。
  - `api_version` や Entra ID の設定は使いません。`api_base` と `api_key` を必ず書いてください。なければ起動時のエラーにします。LiteLLM は、`api_base` がないとキーを OpenAI へ送り、`api_key` がないと `OPENAI_API_KEY` を `api_base` へ送ります。
  - コスト: LiteLLM と同じく、ストリームでない Responses API は Azure の行で、それ以外は OpenAI の行で計算します。`azure/mistral-large-latest` は Azure の行しかないので、ほかの呼び出しとストリームのコストは 0 です。正しく数えるには `base_model`（`mistral/mistral-large-latest` など）か単価を設定してください。
  - LiteLLM は、Responses API と Messages API のストリームをプロバイダにはストリームなしで頼み、答えを受け取ってからイベントに分けて返します。meteor-llm は、プロバイダからストリームで受け取って返します。
- まだ対応していないもの: `count_tokens`（400）、`azure_ad_token` の `oidc/` と `azure_username` / `azure_password`（起動時にエラー）、Azure AI Foundry のモデル（`azure_ai/`）。
- 実機テストはありません（無料の API キーがなく、個人と組織でデプロイメントの形も違うため）。代わりに、LiteLLM 自身を公式イメージで動かして作った期待値（送る URL・ヘッダ・ボディと返す応答・エラー）と、`mise run test:compat` での LiteLLM との突き合わせで確かめています。
