# 設定

[`config.example.yaml`](../config.example.yaml) が一通りの例です（テストで読み込みを検証しています）。

- YAML は LiteLLM と同じく YAML 1.1（PyYAML の `safe_load`）として読みます。クォートしない値は次のように読まれます。
  - `yes` / `no` / `on` / `off` は真偽値、`010` は 8 進数（8）、`1:30` は 60 進数（90）、`1_000` は 1000、`2024-10-21` は日付です。`1e-6` は文字列ですが（数値は `1.0e-6`）、秒数や価格などの数値の項目では数値として使います。`router_settings` の回数と秒数、`litellm_settings` の `num_retries`・`max_fallbacks`・`allowed_fails` は LiteLLM と同じく読みます。回数は小数点以下を切り捨て、読めない値は警告を出して既定値にします（読めない `litellm_settings.allowed_fails` はエラー）。リトライの方針（`retry_policy` など）と、`latency-based-routing`・`usage-based-routing-v2` が使う `routing_strategy_args` の読めない値はエラーです。このうち整数の項目には `3` か `"3"` か `3.0` と書いてください（`3e0` は読めません）。
  - 同じキーを 2 回書くと、後のものが有効です。`<<: [*a, *b]` では先に書いた `*a` が優先され、`<<` を 2 つ書くと後の `<<` が優先されます。1 つのファイルに書ける文書は 1 つです。
  - `model_name` と `model_info.id` が文字列でないときは、Python が書く文字列にします（`4.10` は `4.1`、`on` は `True`）。
  - 文字列でなければならない項目（`api_key`、`api_version`、`extra_headers` の値、`master_key` など）が数値・真偽値・日付として読まれると、起動時にエラーにします。`api_version: "2024-10-21"` のようにクォートしてください。LiteLLM はそのデプロイメントを外して起動するか、呼び出しのたびに失敗するか、起動しません。
  - LiteLLM と同じく、最上位のキー、`model_list` の項目・`litellm_params`・`model_info` のキー、`litellm_settings`・`general_settings`・`router_settings` の中のすべてのキーは文字列でなければなりません。この 3 つの設定の中には、クォートしない日付も書けません。どちらも起動時にエラーにします。
  - YAML の誤りや、型の違う値のエラーは、項目の名前か行と列を示し、書かれた値は示しません（キーやパスワードかもしれないため）。
- 最上位の `include` に、ほかの設定ファイルをリストで書けます（`include: [models.yaml, guardrails.yaml]`）。
  - リストの項目（`model_list` など）は後ろにつなぎ、ほかの項目（`general_settings` など）は読み込んだファイルの値で**丸ごと**置き換えます。
  - パスは、書いたファイルのあるディレクトリから探し、なければ最初の設定ファイルのディレクトリから探します（警告をログに出します）。読み込んだファイルの中にも `include` を書けます。同じファイルは 1 度だけ読みます。
  - ファイルがないとき、中身がキーと値の形でないときはエラーです。
- `os.environ/NAME` は環境変数 NAME の値に置き換わります（未設定はエラー）。数値（`timeout` など）や真偽値（`default_on` など）の項目にも書けます。置き換えるのは値だけで、マッピングのキーは置き換えません。
- リスト項目（`master_key`、`callbacks`、`success_callback`、`failure_callback`）はカンマ区切りの文字列も受け付けるので、`master_key: os.environ/MASTER_KEYS`（`MASTER_KEYS=sk-a,sk-b`）のように 1 つの環境変数で複数の値を渡せます。
- `master_key` がなければ `LITELLM_MASTER_KEY`（カンマ区切り可）を使います。`master_key` や `LITELLM_MASTER_KEY` を書いたのに中身が空（空の環境変数など）のときも、起動時にエラーにします。
- master key がないとき、または LiteLLM のドキュメントに載っている `sk-1234` を使ったときは、LiteLLM と同じく起動しません。ローカルでの開発に限り、`general_settings.dangerously_permit_weak_or_unset_master_key: true` か環境変数 `LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=true` で起動できます（起動時に警告）。この設定で master key なしで起動すると、すべてのリクエストを認証せずに通します。公開する環境では使わないでください。
- 対応していない設定は起動時に警告します。ただし、アクセスを制限する `general_settings`（`allowed_ips`、`custom_auth`、`enable_jwt_auth`、`litellm_jwtauth`、`enable_oauth2_auth`、`allowed_routes`、`admin_only_routes`、`role_permissions`）は、無視すると締め出すはずの呼び出しを通してしまうため起動時にエラーにします。`model_list` と `guardrails` の各項目の知らないキー（`model_nme` のような綴り間違い）もエラーです。`model_list` は `openai/...`、`anthropic/...`、`bedrock/...`（[AWS Bedrock](bedrock.md)）、`azure/<デプロイメント名>`（[Azure OpenAI](azure.md)）、`typesafe/...`（[System One（Jev）](systemone.md)）です。
- `timeout`（秒）は LiteLLM と同じく、応答ヘッダが届くまでと、本文の読み取り 1 回ごとの上限です。呼び出し全体の上限ではないため、少しずつ届く長いストリームは途中で切れません。`stream_timeout` を書くと、ストリームではそちらを使います。`timeout` のないデプロイメントは `litellm_settings.request_timeout`、なければ環境変数 `REQUEST_TIMEOUT`、なければ 600 秒です。
- ストリームの途中で上流の接続が切れたり、`timeout` を超えて何も届かなくなったりしたときは、LiteLLM と同じく、クライアントの API のエラーイベントでストリームを終えます（Messages API は `error` イベント、Responses API は `response.failed`。タイムアウトは `request_timeout`、それ以外は `server_error` / `api_error`）。
- 上流がストリームの中でエラーを返したとき（Messages API の `error` イベント、Responses API の `response.failed` / `error`）は、クライアントの形式で流したうえで、コールバックには失敗として記録します。LiteLLM は Anthropic のストリームをそのまま流すときだけ成功として記録しますが、meteor-llm はどの経路でも失敗にそろえます。
- 保存されたレスポンス（Responses API）は、作ったキーの持ち主だけが使えます。レスポンス ID は環境変数 `LITELLM_SALT_KEY`、なければ `master_key` で暗号化します。`general_settings` の `disable_responses_id_security`、`allow_unmanaged_response_ids`、`encryption_algorithm` で変えられます（[レスポンス ID](api-translation.md#レスポンス-id)）。
- 仮想キーが `file_search` で使えるベクトルストアは、キーの一覧にあるものだけです。`general_settings.vector_store_deny_by_default: false` で、一覧のないキーにどれでも許します（[使えるベクトルストア](virtual-keys.md#使えるベクトルストア)）。
- `general_settings.file_deny_by_default: true` で、仮想キーが ID で使えるファイルも、キーの一覧にあるものと、自分の呼び出しが作ったものだけにします（既定は `false`。LiteLLM にはない設定です。[使えるファイル](virtual-keys.md#使えるファイル)）。
- `litellm_settings.cache` と `cache_params` で応答キャッシュを有効にします（[応答キャッシュ](cache.md)）。
- `api_key` のないデプロイメントは、LiteLLM と同じく環境変数 `OPENAI_API_KEY`（`openai/...`）/ `ANTHROPIC_API_KEY`（`anthropic/...`）/ `AZURE_OPENAI_API_KEY`・`AZURE_API_KEY`（`azure/...`）/ `TYPESAFE_API_KEY`（`typesafe/...`）のキーを使います。空白だけのキーは未設定として扱います。
