# 設定

[`config.example.yaml`](../config.example.yaml) が一通りの例です（テストで読み込みを検証しています）。

- YAML は LiteLLM と同じく YAML 1.1（PyYAML の `safe_load`）として読みます。クォートしない値は次のように読まれます。
  - `yes` / `no` / `on` / `off` は真偽値、`010` は 8 進数（8）、`1:30` は 60 進数（90）、`1_000` は 1000、`2024-10-21` は日付です。`1e-6` は文字列ですが（数値は `1.0e-6`）、秒数や価格などの数値の項目では数値として使います。
  - 同じキーを 2 回書くと、後のものが有効です。`<<: [*a, *b]` では先に書いた `*a` が優先され、`<<` を 2 つ書くと後の `<<` が優先されます。1 つのファイルに書ける文書は 1 つです。
  - `model_info.id` が文字列でないときは、Python が書く文字列にします（`on` は `True`）。数字だけの小数（`4.10`）や日付は使えません（次の項目）。
  - `model_list` の項目に、型の違う値の設定（クォートしない `api_version: 2024-10-21` や数字だけの `api_key` など）があると、LiteLLM と同じく、**その項目だけを外して起動します**。外した項目の番号・`model_name`・設定の名前を警告でログに出し、値は出しません。`/v1/models` にも出しません。残りのデプロイメントがないモデルグループへの呼び出しは 400（`There are no healthy deployments for this model`）になり、フォールバックがあればそちらを使います。`auto_router/complexity_router` の設定の誤りと、`model_info.supported_environments` に環境変数 `LITELLM_ENVIRONMENT` の値（`development` / `staging` / `production`）がない項目も同じです。
  - `extra_headers` の名前や値が文字列でない（`x-build: 0123` など）デプロイメントは起動しますが、呼び出しは送る前に失敗します（多くは 500。API とプロバイダーで LiteLLM と同じステータスを返します）。`litellm_params.base_model` が文字列でないときも、それを使う API の呼び出しが失敗します。起動時に警告をログに出します。
  - `model_name` が文字列でないときは、`/v1/models` には Python が書く文字列で出します（`4.10` は `4.1`、`on` は `True`）。`on`（`True`）のように LiteLLM のルーターが別の名前（`true`）で持つものは、一覧に出ても呼び出しは 400 になります。
  - `litellm_params.model` と `master_key`、`cost_queue` の文字列の項目が、数値・真偽値・日付として読まれると、起動時にエラーにします。クォートしてください。
  - LiteLLM と同じく、最上位のキー、`model_list` の項目・`litellm_params`・`model_info` のキー、`litellm_settings`・`general_settings`・`router_settings`・`environment_variables` の中のすべてのキーは文字列でなければなりません。この 4 つの設定の中には、クォートしない日付も書けません。どちらも起動時にエラーにします。
  - YAML の誤りや、型の違う値のエラーは、項目の名前か行と列を示し、書かれた値は示しません（キーやパスワードかもしれないため）。
- 最上位の `include` に、ほかの設定ファイルをリストで書けます（`include: [models.yaml, guardrails.yaml]`）。
  - リストの項目（`model_list` など）は後ろにつなぎ、ほかの項目（`general_settings` など）は読み込んだファイルの値で**丸ごと**置き換えます。
  - パスは、書いたファイルのあるディレクトリから探し、なければ最初の設定ファイルのディレクトリから探します（警告をログに出します）。読み込んだファイルの中にも `include` を書けます。同じファイルは 1 度だけ読みます。
  - ファイルがないとき、中身がキーと値の形でないときはエラーです。
- `os.environ/NAME` は環境変数 NAME の値に置き換わります（未設定はエラー）。数値（`timeout` など）や真偽値（`default_on` など）の項目にも書けます。置き換えるのは値だけで、マッピングのキーは置き換えません。
  - `model_list` の中で、環境変数の値が `true` / `false`（大文字と小文字、前後の空白は問わない）のものは、LiteLLM と同じく真偽値として読みます。
- 最上位の `environment_variables` に書いた名前と値は、LiteLLM と同じく、起動時にプロセスの環境変数に設定します（すでにある値は上書きし、名前だけを警告でログに出します）。
  - 値は Python が書く文字列にします（`010` は `8`、`yes` は `True`、`~` は `None`）。文字列のまま渡したい値はクォートしてください。
  - `os.environ/NAME` は設定する前の環境で置き換えるので、ここで設定した値は見えません。設定ファイルに書かなかったときに環境変数を使う項目（`OPENAI_API_KEY`、`LITELLM_MASTER_KEY`、`DATABASE_URL`、`REQUEST_TIMEOUT` など）には効きます。
  - `PATH`、`LD_PRELOAD`、`LD_LIBRARY_PATH`、`DYLD_LIBRARY_PATH`、`DYLD_INSERT_LIBRARIES`、`PYTHONPATH`、`PYTHONSTARTUP`、`PYTHONHOME`、`HOME`、`USER`、`SHELL`、`LOGNAME`、`NO_PROXY`、`no_proxy`、`LITELLM_ENABLE_MCP_STDIO` は設定しません（警告をログに出します）。
- リスト項目（`master_key`、`callbacks`、`success_callback`、`failure_callback`）はカンマ区切りの文字列も受け付けるので、`master_key: os.environ/MASTER_KEYS`（`MASTER_KEYS=sk-a,sk-b`）のように 1 つの環境変数で複数の値を渡せます。
- `master_key` がなければ `LITELLM_MASTER_KEY`（カンマ区切り可）を使います。`master_key` や `LITELLM_MASTER_KEY` を書いたのに中身が空（空の環境変数など）のときも、起動時にエラーにします。
- master key がないとき、または LiteLLM のドキュメントに載っている `sk-1234` を使ったときは、LiteLLM と同じく起動しません。ローカルでの開発に限り、`general_settings.dangerously_permit_weak_or_unset_master_key: true` か環境変数 `LITELLM_DANGEROUSLY_PERMIT_WEAK_OR_UNSET_MASTER_KEY=true` で起動できます（起動時に警告）。この設定で master key なしで起動すると、すべてのリクエストを認証せずに通します。公開する環境では使わないでください。
- 対応していない設定は起動時に警告します。ただし、アクセスを制限する `general_settings`（`allowed_ips`、`custom_auth`、`enable_jwt_auth`、`litellm_jwtauth`、`enable_oauth2_auth`、`allowed_routes`、`admin_only_routes`、`role_permissions`）は、無視すると締め出すはずの呼び出しを通してしまうため起動時にエラーにします。`model_list` と `guardrails` の各項目の知らないキー（`model_nme` のような綴り間違い）もエラーです。`model_list` は `openai/...`、`anthropic/...`、`bedrock/...`（[AWS Bedrock](bedrock.md)）、`azure/<デプロイメント名>`（[Azure OpenAI](azure.md)）、`typesafe/...`（[System One（Jev）](systemone.md)）です。
- `timeout`（秒）は LiteLLM と同じく、応答ヘッダが届くまでと、本文の読み取り 1 回ごとの上限です。呼び出し全体の上限ではないため、少しずつ届く長いストリームは途中で切れません。`stream_timeout` を書くと、ストリームではそちらを使います。`timeout` のないデプロイメントは `litellm_settings.request_timeout`、なければ環境変数 `REQUEST_TIMEOUT`、なければ 600 秒です。
- ストリームの途中で上流の接続が切れたり、`timeout` を超えて何も届かなくなったりしたときは、LiteLLM と同じく、クライアントの API のエラーイベントでストリームを終えます（Messages API は `error` イベント、Responses API は `response.failed`。タイムアウトは `request_timeout`、それ以外は `server_error` / `api_error`）。
- 上流がストリームの中でエラーを返したとき（Messages API の `error` イベント、Responses API の `response.failed` / `error`）は、クライアントの形式で流したうえで、コールバックには失敗として記録します。LiteLLM は Anthropic のストリームをそのまま流すときだけ成功として記録しますが、meteor-llm はどの経路でも失敗にそろえます。
- `litellm_settings.cache` と `cache_params` で応答キャッシュを有効にします（[応答キャッシュ](cache.md)）。
- `api_key` のないデプロイメントは、LiteLLM と同じく環境変数 `OPENAI_API_KEY`（`openai/...`）/ `ANTHROPIC_API_KEY`（`anthropic/...`）/ `AZURE_OPENAI_API_KEY`・`AZURE_API_KEY`（`azure/...`）/ `TYPESAFE_API_KEY`（`typesafe/...`）のキーを使います。空白だけのキーは未設定として扱います。
