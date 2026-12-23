# System One（Jev）

TypeSafe の System One API（Jev）を扱います。送り先は 2 通りです。

- **TypeSafe の Jev**（`typesafe/...`）: LiteLLM の `POST /v1/systemone`（`litellm.asystemone`）を移植したものです。
- **LocalJev 方式**（`localjev/<モデルグループ>`）: meteor-llm 独自です。Jev の問いに、`model_list` にある普通の chat のモデルで答えます（[LocalJev 方式のバックエンド](#localjev-方式のバックエンド)）。

Jev は「文書（`state`）について、決まった形式の問い（`questions`）に答える」API です。答えは自由な文章ではなく、問いの種類ごとに決まった形の数値で返ります。

| 問いの `type` | 答え |
| --- | --- |
| `noul` | はい／いいえの確率（`noul`: 0〜1） |
| `choice` | 選択肢のどれか（`choice`）、その確信度（`confidence`）、選択肢ごとの確率（`probabilities`） |
| `score` | 段階の期待値（`score`）、確信度、段階ごとの確率と名前（`legend`） |
| `box` | 画像の中の位置（`box`: `top`・`bottom`・`left`・`right`） |

## 設定

`typesafe/<モデル>` のデプロイメントを書きます。

```yaml
model_list:
  - model_name: jev
    litellm_params:
      model: typesafe/jev-latest
      api_key: os.environ/TYPESAFE_API_KEY   # 省略時も TYPESAFE_API_KEY
      # api_base: https://api.typesafe.ai    # 省略時は TYPESAFE_API_BASE、それもなければこの値
```

- `api_base` は末尾の `/v1` があってもなくても構いません。どちらも `{api_base}/v1/systemone` に送ります。
- キーは `Authorization: Bearer <api_key>` で送ります。キーのないデプロイメントへの呼び出しは 401 `AuthenticationError` です。
- `api_base` が `http://`（TLS なし）でも、LiteLLM と同じく受け付けてキーを送ります。社内の中継などを挟む場合を除き、`https://` を使ってください。
- `typesafe` のデプロイメントが受けるのは System One の呼び出しだけです。Responses API・Messages API・Chat Completions API の呼び出しは 400 です。
- 逆に、System One の呼び出しを `typesafe`・`localjev` 以外のデプロイメントに送ると、LiteLLM と同じく 400 `"Unknown Decisions provider '<プロバイダー>'"` です。
- リトライ・フォールバック・クールダウンは、ほかの呼び出しと同じルーターの設定に従います（[ルーター](router.md)）。
- フォールバック先に書いたパラメーター（`state`・`extra_headers`・`drop_params` など）は、そのフォールバックの呼び出しでボディより優先します。LiteLLM と同じです。たとえばボディの `drop_params: true` は、フォールバック先の `drop_params: false` で打ち消せます。
- ログの `end_user` は、`user`・`metadata.user_id` が無ければ `safety_identifier` を使います。`safety_identifier` を落とした（`drop_params`）呼び出しでも同じです。LiteLLM と同じです。
- pre-call のフックがボディ（`state` や `questions`）を書き換えたときは、書き換えた後のボディで呼び出します。LiteLLM と同じです。

## 呼び出し

```sh
curl http://localhost:4000/v1/systemone \
  -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{
    "model": "jev",
    "state": "Customer wrote: I was charged twice for order #4411 and want one charge refunded today.",
    "questions": {
      "is_refund_request": {"type": "noul", "instructions": "Is the customer asking for a refund?"},
      "urgency": {"type": "choice", "instructions": "How urgent is this?",
                  "criteria": {"low": "can wait a week", "high": "needs action today"}},
      "frustration": {"type": "score", "instructions": "How frustrated is the customer?",
                      "criteria": ["calm", "mildly annoyed", "angry"]}
    }
  }'
```

```json
{"model":"jev-1.14.0","answers":{
  "is_refund_request":{"type":"noul","noul":0.9},
  "urgency":{"type":"choice","choice":"high","confidence":0.5,"probabilities":{"low":0.25,"high":0.75}},
  "frustration":{"type":"score","score":1.0,"confidence":0.4,
                 "legend":{"0":"calm","1":"mildly annoyed","2":"angry"},
                 "probabilities":{"0":0.25,"1":0.5,"2":0.25}}},
 "usage":{"input_tokens":1000,"output_tokens":3}}
```

- `/systemone`（`/v1` なし）でも同じです。
- ストリーミングはありません。`"stream": true` を付けても、普通の JSON で答えます。
- 応答キャッシュの対象ではありません（LiteLLM も対象にしていません）。

### 上流に送るもの

- ボディは `model`（`typesafe/` を外したもの）・`state`・`questions`・`images`・`assets` などの、System One のフィールドだけです。`temperature` や `metadata` のような、それ以外のトップレベルのフィールドは送りません。
- 問いの中の知らないフィールド（例: `"foo": 1`）は、そのまま送ります。
- ヘッダーは、`extra_headers` と、クライアントの `typesafe-danger-zone-*` ヘッダーです（同じ名前なら後者が勝ちます）。
  - 名前の比べ方は大文字小文字を区別します（LiteLLM と同じ）。クライアントのヘッダーは小文字の名前になるので、`extra_headers` に `Typesafe-Danger-Zone-Images` のような大文字を含む名前があると、両方の値を `, ` でつないだ 1 行（例: `true, false`）として送ります。TypeSafe がこの値をどう扱うかは保証できないので、`extra_headers` の danger-zone ヘッダーは小文字の名前で書いてください。
  - `extra_headers` は、ボディに `extra_headers` があればボディのもの（`null` や `{}` でも、その値）、なければデプロイメントのものです。LiteLLM と同じく、両方を混ぜません。
  - `extra_headers` は、名前と値を LiteLLM と同じ規則で検査します。不正なものは 400 です。`drop_params` が真なら、不正なものだけを落とします。
  - `Authorization` と `Content-Type` は、`extra_headers` にあっても、デプロイメントのキーと `application/json` で置き換えます。

### 危険な機能の opt-in

TypeSafe は、一部の機能を `typesafe-danger-zone-*` ヘッダーで opt-in させます。LiteLLM と同じく、ヘッダーがないと 400 `UnsupportedParamsError` です。

| 機能 | 必要なもの |
| --- | --- |
| `assets`（画像） | `typesafe-danger-zone-images: true` |
| `box` の問い | 上のヘッダーと、モデルが box に対応していること（`jev-latest`・`jev-preview`・`jev-1.14.0`。`jev-1.13.0` は非対応）。`model_info.supports_box_questions: true` でも対応扱いにできます |
| 長い入力 | `typesafe-danger-zone-long-context: true`（そのまま上流に送ります。meteor-llm は長さを検査しません） |

- System One 形式の `images` は、TypeSafe では常に未対応です（400 `UnsupportedParamsError`）。
- `audio`・`videos` も、既定では未対応です（LiteLLM のコストマップの `typesafe/jev-*` はどれも対応していません）。デプロイメントの `model_info.supports_audio_input: true`・`supports_video_input: true` で対応扱いにでき、そのときは `drop_params` が真でも落とさずに上流に送ります。このフラグが効くのは、`model_info.mode` が未指定・`decisions`・`evaluation` のときだけです。`chat` などほかの mode ではフラグを無視して、コストマップのとおりに扱います。`typesafe/jev-*` はどれも未対応なので、`drop_params` が偽なら 400、真なら落とします。LiteLLM と同じです。
- `drop_params` が真なら、未対応のものを落として送ります。落とした結果、問いが 1 つも残らなければ 400 です。

## 検証

LiteLLM と同じ規則でリクエストを検証します。

- `state` は必須です。文字列・オブジェクト・配列のどれかです。
- `questions` は 1 つ以上の問いを持つオブジェクトです。問いの名前は 1 文字以上です。
- `noul` は `instructions` か `criteria` のどちらかが必要です。
- `choice` の `criteria` は 1〜255 個、`score` の `criteria` は 1〜10 個です。
- `type` が上の 4 つのどれでもなければ 400 です。
- `input` を持つボディは 400 です（OpenAI の Decisions 形式です。`/v1/decisions` は未対応です）。

違反は 400 `BadRequestError`（`"Invalid Decisions request: ..."`）です。LiteLLM の文面は pydantic のエラーの文字列なので、meteor-llm は同じ文面にはしていません。ステータス・例外クラス・`type`・`code` は同じです。

LiteLLM と同じく、ボディの検証（`state` や `questions` の形）で断った呼び出しはログを出しません。モデルを決めた後の失敗（`input`、未対応のプロバイダー、未対応の機能）はログを出します。

キーが認証できない呼び出しは、ボディを検証する前に断り、ほかの API と同じく失敗のログを出します（ボディが上の規則に違反していても出します）。LiteLLM と同じです。ログの `messages` は `default-message-value` で、`requester_metadata` は空です。

## 応答

TypeSafe の答えを、LiteLLM と同じく次のように整えて返します。

- `score` の `legend` が配列なら、`{"0": ..., "1": ...}` に直します。
- 聞いていない問いの答えと、問いと種類の違う答えは捨てます。
- `score` の `probabilities` のうち、段階の範囲の外のものは捨てます。
- `model` や `usage` がなければ `null` を返します。トップレベルと `usage` の、それ以外のフィールド（`request_id`・`cost` など）は残します。

答えが JSON でない、形が違う、`choice` や `score` に `confidence` がない、のどれかなら 500 `InternalServerError` です。ルーターはこれをほかの 5xx と同じくリトライします。

## エラー

TypeSafe のエラーは、LiteLLM と同じく状態コードから例外クラスを決め、プロキシのエラーの形式で返します。TypeSafe のエラーのボディはそのまま返しません。

| TypeSafe | クライアントへ | `type` | リトライ |
| --- | --- | --- | --- |
| 400 | 400 `BadRequestError` | `invalid_request_error` | しない |
| 401 | 401 `AuthenticationError` | `authentication_error` | しない |
| 403 | 403 `PermissionDeniedError` | `permission_error` | しない |
| 404 | 404 `NotFoundError` | `invalid_request_error` | しない |
| 408 | 408 `Timeout` | `invalid_request_error` | する |
| 422 | 422 `BadRequestError` | `invalid_request_error` | しない |
| 429 | 429 `RateLimitError` | `throttling_error` | する |
| 500 / 502 / 503 | `InternalServerError` / `BadGatewayError` / `ServiceUnavailableError` | `internal_server_error` | する |
| 529 | 529 `APIError` | `internal_server_error` | する |

## ガードレールとフック

System One の呼び出しも、ほかの呼び出しと同じくフック（pre_call・during_call・post_call）とガードレールを通ります。pre_call のフックが書き換えたボディは、そのまま送ります。

- ガードレールが検査するのは、LiteLLM と同じく `messages` だけです。System One のリクエストには `messages` がないので、`state`・`questions`・答えの `answers` は、入力・出力のどちらのガードレールにも検査されません。マスキングもされません。
- `state` に検査が必要な内容が入る場合は、pre_call のフックで検査するか、呼び出す側で取り除いてください。

## コスト

LiteLLM のコストマップの `typesafe/jev-*` の行で計算します（入力 1 トークン 4.2e-08 USD、出力 0）。

- 価格の行は、TypeSafe が答えた `model`（例: `jev-1.14.0`）の行、なければデプロイメントのモデルの行です。
- `usage.cost` があれば、その値を請求します（[コスト集計と上限](cost.md)）。ただし、デプロイメントに単価（`input_cost_per_token` など）を設定したときは、`usage.cost` があってもその単価で計算します。ほかのプロバイダーと同じく、LiteLLM と同じです。
- `usage` のない答えは計算しません。
- 値引きと上乗せ（`cost_discount_config`・`cost_margin_config`）は、ほかの呼び出しと同じく `typesafe` に対しても使えます。
- キューで集計する場合（[集計のキュー](cost.md#集計のキュー)）、価格はキューを読むプロセスがその単価表で計算します。`typesafe/jev-*` の行を持たない古いプロセスは、`usage.cost` のない答えを 0 と数えます（そのバッチは版 1 なので、捨てずに読みます）。System One を使い始める前に、キューを読むプロセスを先に新しくしてください。

## ログ

- `call_type` は `asystemone` です。
- `messages` は `[{"role": "user", "content": <state・questions などの JSON>}]` です。JSON は LiteLLM と同じく Python の `json.dumps` の形（`", "` と `": "` の区切り、ASCII 以外は `\uXXXX`）です。
- `model_parameters` は空です。
- `response` はクライアントに返した JSON です。`prompt_tokens` は `input_tokens`、`completion_tokens` は `output_tokens` です。

## LocalJev 方式のバックエンド

[LocalJev](https://github.com/githubnext/localjev)（MIT）の方式を移植したものです。Jev と同じ形のリクエストに、普通の chat のモデルで、Jev と同じ形の答えを返します。TypeSafe の SDK や、Jev を呼ぶコードをそのまま使えます。

### 設定

```yaml
model_list:
  - model_name: gpt-4o-mini             # 答えるモデル（普通の chat のデプロイメント。単独でも呼べる）
    litellm_params:
      model: openai/gpt-4o-mini
      api_key: os.environ/OPENAI_API_KEY
  - model_name: jev-latest              # Jev の SDK の既定のモデル名で呼べる
    litellm_params:
      model: localjev/gpt-4o-mini       # localjev/<model_list のモデルグループ>
      localjev:                         # すべて省略可（括弧の中は既定）
        malformed_retries: 2            # 答えが読めなかったときに聞き直す回数（2）
        max_output_tokens: 2048         # 1 回の chat の max_tokens（2048）
        temperature: 0                  # （0）
        questions_per_call: 16          # 1 回の chat で聞く問いの数（16）
        outcomes_per_call: 128          # 1 回の chat で聞く選択肢・段階の数。noul は 1 と数える（128）
        seed: false                     # リクエストから作った seed を送る（送らない）
        # chat_template_kwargs: {enable_thinking: false}   # chat_template_kwargs を送る（送らない）。
        #                                                   # vLLM などのローカルのモデル向け。OpenAI・Bedrock では書かない（知らないパラメータとして拒否されることがある）
  - model_name: jev-cloud               # TypeSafe の Jev
    litellm_params:
      model: typesafe/jev-latest
router_settings:
  fallbacks: [{jev-cloud: [jev-latest]}]   # TypeSafe が落ちたら LocalJev 方式で答える
```

- `localjev/` の後ろは、同じ `model_list` のモデルグループの名前です。そのグループには、Chat Completions で呼べる chat のデプロイメント（openai・azure・Bedrock の Converse）を置きます。ないグループ、`localjev` や `typesafe` のグループは起動時のエラーです。
- chat の呼び出しは、そのグループへの普通の Chat Completions の呼び出しと同じく、ルーター（振り分け・リトライ・クールダウン）とプロバイダーごとの変換を通ります。`response_format` の strict な JSON schema も、Bedrock の Converse では Converse の形に変換して送ります。
- LiteLLM は知らないプロバイダーの接頭辞（`localjev/`）を持つデプロイメントを起動時に黙って捨てるので、同じ `config.yaml` を LiteLLM に読ませても起動できます（その行だけが効きません）。

### 答え方

1. 問いに内部の名前（`q1`、`q2`、…）を付け、問いと選択肢を並べたシステムプロンプトと、`<document>` で囲んだ `state` を送ります。プロンプトの文面は LocalJev のものそのままです。
2. 答えの形は strict な JSON schema（`localjev_evaluation`）で指定します。choice と score は選択肢ごとの確率の配列、noul は「はい」の確率です。
3. 問いが多いときは、`questions_per_call` と `outcomes_per_call` の範囲で分けて、順に送ります。1 つの問いだけで `outcomes_per_call` を超えるとき（選択肢が 129 個の choice など）は、その問いだけを 1 回で送ります。どちらも分け方の目安で、1 回の chat の厳密な上限ではありません。LocalJev と同じです。
4. 答えが JSON でない、形が違う、確率が範囲の外、のどれかなら、何が違ったかを伝えて `malformed_retries` 回まで聞き直します。
5. 確率は合計が 1 になるように割り直します。choice は確率が最大の選択肢、score は段階の期待値です。confidence は `1 − H(p) / ln n`（H はエントロピー、n は選択肢の数）です。

応答の `model` は、最後に答えた chat のモデル（例: `gpt-4o-mini-2024-07-18`）です。

### コストとログ

- ログは System One の呼び出し 1 件だけです（`custom_llm_provider: localjev`、`model: localjev/<グループ>`）。中の chat の呼び出しはログを出しません。
- `usage` は、すべての chat の呼び出し（聞き直しも含む）のトークンの合計です。答えを読めずにルーターがリトライした試行の chat も含みます。
- コストは、それぞれの chat の呼び出しを、答えたデプロイメントの価格と値引き・上乗せ（`cost_discount_config`・`cost_margin_config`）で計算したものの合計です。LocalJev のデプロイメント自身の価格や値引き・上乗せは使いません。予算とキーの使用量にも、この合計を 1 回だけ数えます。
- 中の chat の呼び出しは、ガードレール・フック・応答キャッシュを通りません。外側の System One の呼び出しのフックは動きます（during_call のガードレールとモデレーションのフックは chat が答えている間に動き、拒否すると chat を取り消します）。
- 最後まで失敗した呼び出しでも、中の chat がそれまでに使った分は上流に請求されています。そのため、その分のコストを予算とキーの使用量に数えます。ログは、ほかの失敗と同じくコストなしです。
- クライアントが途中で切断しても、中の chat は最後まで答えさせ、そのコストを予算とキーの使用量に数えます（ほかの呼び出しと同じく、上流は切断しても請求するためです）。chat を取り消すのは、モデレーションのフックが拒否したときだけです。
- キューで集計する場合（[集計のキュー](cost.md#集計のキュー)）、この chat の金額は計算済みでバッチに載ります。このバッチは版 2 なので、キューを読むプロセスを先に新しくしてください。
- LocalJev 方式の試行が失敗し、フォールバック先の `typesafe` などが答えた場合、応答とログの `usage` は答えたデプロイメントのものだけです（TypeSafe の請求と突き合わせられるように、書き換えません）。一方でコスト（ログの `response_cost`、予算、キーの使用量）には、失敗した試行の chat の分も足します。上流はその分も請求しているためです。

### エラー

- chat の呼び出しのエラーは、そのプロバイダーの例外のまま返します（429 なら `RateLimitError`）。外側のルーターも、それでリトライとフォールバックをします。
- 聞き直しても答えが読めなければ 500 `InternalServerError`（`"LocaljevException - model output remained invalid after N attempt(s): ..."`）です。
- `box` の問い、`images`・`assets`・`audio`・`videos`・`safety_identifier` は未対応です（400 `UnsupportedParamsError`。`drop_params` が真なら落とします）。

### LocalJev との違い

- `seed` と `chat_template_kwargs` は、設定したときだけ送ります。LocalJev は常に送りますが、OpenAI や Bedrock などは知らないパラメータを拒否することがあるためです。
- 選択肢が 1 つの choice と score にも答えます（confidence は 1）。LocalJev は 2 つ以上を求めます。
- 問いと選択肢の順は、リクエストの JSON の順のままです。JavaScript は `"1"` や `"20"` のような整数のようなキーを先に並べるので、そういうキーのときだけ LocalJev と順が変わります。
- HTTP サーバー、同時実行数と待ち行列（`MAX_INFLIGHT`・`MAX_QUEUE`）、`/ready`、モデル名の別名、エラーのステータス（422・502・503・529）は移植していません。同時実行数は、答えるデプロイメントの `max_parallel_requests` や `rpm` で抑えてください。
- 応答の `model` は、LocalJev の固定の名前（`localjev-0.2`）ではなく、実際に答えたモデルです。

## LiteLLM との違い

- `"stream": true` の呼び出しで、LiteLLM は成功のログを出しません（そのためコストも集計されません）。meteor-llm はほかの呼び出しと同じくログを出し、コストを集計します。
- 検証のエラーの文面は meteor-llm 独自です（上述）。
- 上流の応答の `usage` の `input_tokens`・`output_tokens`（とその和）が 64 ビットの符号付き整数を超えるとき、LiteLLM はその数のままログとコストに使います。meteor-llm は読めない応答として失敗にします。`cached_tokens`・`cache_write_tokens` が同じ範囲を超えるとき、LiteLLM はその数で（符号なし 64 ビットも超えるならコストなしに）、meteor-llm は 64 ビットの符号付き整数の最大値でコストを計算します（符号なし 64 ビットも超えるなら同じくコストなし）。

## 未対応のもの

- `POST /v1/decisions`（OpenAI の Decisions 形式）と、その TypeSafe への変換。
- System One の呼び出しを OpenAI・Azure OpenAI のデプロイメント（`/v1/decisions`）に変換して送ること。
- `typesafe` 以外の Decisions のプロバイダー（openrouter・gemini など）。
- 画像の URL を取得して埋め込む処理、`health_check_questions`、`/v1/extraction`。
