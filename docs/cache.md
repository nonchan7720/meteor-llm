# 応答キャッシュ

LiteLLM の応答キャッシュ（`litellm_settings.cache`）を移植したものです。同じリクエストがもう一度来たら、プロバイダを呼ばずに保存した応答を返します。対象は Responses API・Messages API・Chat Completions API の作成の呼び出しです。

LiteLLM との違いは、**保存した応答を仮想キーごとに分けている**ことです。LiteLLM はどのキーにも同じ応答を返しますが、meteor-llm はその応答を作ったキーにしか返しません（[キー](#キー)）。

## 有効にする

```yaml
litellm_settings:
  cache: true
  cache_params:
    type: redis        # local（プロセスのメモリ）か redis
    host: redis.internal
    port: 6379
    ttl: 600           # 秒。省略時は保存先の既定
    namespace: meteor  # キーの接頭辞
    mode: default_on   # default_off ならリクエストが cache.use-cache を付けたときだけ
```

- `cache_params` を書かなければ、LiteLLM と同じく `REDIS_HOST`・`REDIS_PORT`・`REDIS_PASSWORD` の Redis に置きます。
- `cache_params` を書いて `type` を省くと `local` です。
- `local` は最大 200 件、既定 600 秒です。いっぱいになったら、期限切れのものから、次に期限の近いものから捨てます。
- `redis` の既定の有効期間は 60 秒です。LiteLLM と同じく、プロセスの中にもメモリの層（最大 200 件）を持ち、先にそこを読みます。
  - メモリの層の期間は、保存するときも Redis から写すときも既定 600 秒です。Redis の期限が切れたり、ほかのプロセスが消したりした応答も、その間は返すことがあります。
  - `ttl` かリクエストの `cache.ttl` を指定して保存した応答は、メモリの層でもその秒数です。`cache.ttl` のない保存は、まだ期限の来ていないメモリの層の応答の期限を変えません（中身だけ替えます）。
  - `default_in_memory_ttl` を設定すると 600 秒の代わりになり、メモリの層を通す保存では Redis の期間にもなります。
  - Messages API のストリームでない応答は Redis にだけ保存し、ヒットしたときにメモリの層へ写します。`no-cache` で読まなかった呼び出しの Messages API のストリーム（ほかの API から変換したものを除く）も同じです。
  - Redis に書けない・読めないときは、そのメモリの層だけで動きます。キャッシュの失敗で呼び出しは失敗しません（読めなければミス）。
- 使える `cache_params`:
  - `type`、`mode`、`ttl`、`namespace`、`max_messages`
  - `supported_call_types` / `excluded_call_types`
  - `default_in_memory_ttl` / `default_in_redis_ttl` / `default_redis_ttl`
  - Redis の接続: `host`・`port`・`password`・`url` と、ルーターの `cache_kwargs` と同じ redis-py の引数（[ルーター](router.md#接続の設定)）
- `max_messages`（既定 4）を超えるメッセージを持つリクエストは、LiteLLM と同じくキャッシュしません。`null` なら上限なしです。
- `redis_startup_nodes`（クラスタ）は起動時のエラーです。`type: redis` のときの知らないキーも、LiteLLM と同じく起動時のエラーです。ほかの種類のキャッシュのためのキー（`s3_bucket_name` など）は、警告して使いません。
- `router_settings` にも `general_settings.coordination_redis` にも Redis がないときは、LiteLLM と同じく、キャッシュの Redis をルーターの状態の共有にも使います（[ルーター](router.md#redis-での状態の共有)）。

## リクエストごとの制御

リクエストのボディの `cache` で、その呼び出しの扱いを変えられます。`cache` はプロバイダには送らず、ログの `model_parameters` にも入れません。

| キー | 意味 |
| --- | --- |
| `no-cache: true` | キャッシュを読まずにプロバイダを呼ぶ。応答は保存する |
| `no-store: true` | 応答を保存しない |
| `ttl: 秒` | この応答を保存する期間。`null` なら保存先の既定 |
| `s-maxage: 秒`（`s-max-age` も） | これより古い応答は返さない |
| `namespace: 文字列` | キーの接頭辞を変える |
| `use-cache: true` | `mode: default_off` のとき、この呼び出しをキャッシュの対象にする |

- `Cache-Control: no-cache` / `no-store` ヘッダも同じ意味です。ボディの `cache` があればそちらが優先です。
- ボディの `caching: false` は、読むのだけを止めます。
- `metadata.redis_namespace` も、`cache.namespace` の次に効きます。

## キー

キーは LiteLLM の `get_cache_key` と同じ計算です（`pkg/domain/responsecache/key.go`）。

1. モデルグループ、ボディのフィールドの順に、キーの対象のパラメータ（`messages`・`input`・`temperature`・`tools` など。`metadata` は対象外）を `名前: 値` の形で連結します。
2. 値は Python の `str()` / `repr()` の形で書きます。
   - そのため、JSON のフィールドの順序や、`1` と `1.0` の違いもキーに効きます。LiteLLM で別のキーになるリクエストは、meteor-llm でも別のキーです。
   - 期待値は、固定した LiteLLM のイメージで LiteLLM 自身から作っています（`testdata/keys.json`）。
3. その SHA-256 を、仮想キーのハッシュと組み合わせてもう一度ハッシュします。
4. `namespace` があれば `namespace:` を前に付けます。

3 の手順があるので、別のキーの呼び出しは、同じリクエストでもミスになります。マスターキーの呼び出しは、マスターキー同士で共有します。

pre-call のガードレールやフックがボディを書き換えたときは、LiteLLM と同じく書き換えた後のボディでキーを作ります。このときフィールドの順序はクライアントのものではなく Go の順（名前順）になります。

## ヒットしたとき

- ボディは保存したときの応答と同じです。
  - Responses API では、LiteLLM と同じく応答を型に通して返すので、出力の項目に欠けていたフィールドが `null` で入ります（メッセージの `phase`、`output_text` の `logprobs`、関数・カスタムツールの呼び出しの `namespace`、Web 検索の `queries` と `sources`）。
- ヘッダ:
  - `x-litellm-cache-key` が付きます。
  - `x-litellm-response-cost` と内訳はすべて `0.0` です（[請求](#ヒットの請求)を設定したときを除く）。プロバイダが答えていたらキャッシュの読み書きや推論の行があった呼び出しでは、その行も `0.0` で入ります（LiteLLM と同じ）。
  - プロバイダのヘッダ（`llm_provider-*`）は付きません。
- post-call のガードレールとフックは、ヒットにも LiteLLM と同じく実行します。
- ログ:
  - `cache_hit: true`、`response_cost: 0`、`saved_cache_cost`（プロバイダが答えていたらかかった額）を記録します。
  - `cache_key` は、ストリームと Messages API では LiteLLM と同じく `null` です。
  - Chat Completions と Responses API のストリームでない呼び出しでは、`hidden_params.litellm_model_name` はプロバイダの接頭辞のないモデル名です（LiteLLM と同じ）。
  - `id` は `<応答の ID>_cache_hit<時刻>` です。
  - `model_parameters` は空です。
- 予算の集計（`spend`）は増えません。

## ヒットの請求

ヒットはプロバイダに払わないので、既定ではコスト 0 です（LiteLLM と同じ）。プロバイダの原価はかからなくても、利用者にはその分を請求したいときは、`general_settings.cache_hit_cost_ratio` を設定します。meteor-llm 独自の設定です。

```yaml
general_settings:
  cache_hit_cost_ratio: 1   # ヒットにも、プロバイダが答えた場合と同じ額を付ける
```

- 値は 0 以上の数で、既定は 0 です。
- ヒットの `response_cost`、`x-litellm-response-cost`、仮想キーなどの予算の集計（`spend`）は、プロバイダが答えた場合の額にこの倍率を掛けたものになります。`0.5` なら半額です。
- 内訳（`x-litellm-response-cost-input` など）も同じ倍率です。
- `saved_cache_cost` は倍率によらず、プロバイダが答えた場合の額のままです。

## ストリーム

`stream: true` の呼び出しも、LiteLLM と同じくキャッシュします（`pkg/domain/cachereplay`。期待値は LiteLLM 自身から作成）。キーには `stream` が入るので、ストリームとそうでない呼び出しは別のエントリです。

- 保存するのは、最後まで正常に流れたストリームだけです。
  - Chat Completions と Responses API は、ストリームを組み立てた応答を保存します。
  - Responses API を Anthropic や Bedrock（Converse）のデプロイメントへ変換して送ったストリームは、LiteLLM と同じく、変換の途中の Chat Completions の応答を保存します。
  - Messages API は、プロバイダが送ったイベントをそのまま保存します。
- ヒットしたときは、LiteLLM と同じ形のストリームで返します。
  - Chat Completions は単語ごとのチャンクで返し、`stream_options.include_usage` があれば usage のチャンクも付けます。プロキシはどのストリームにも usage を求めるので、`include_usage` の有無は同じエントリになります。
  - Responses API は、`response.created` から `response.completed` までのイベントを組み立て直し、テキストを 5 文字ずつの delta で返します。
  - Chat Completions の応答を保存した Responses API のエントリは、LiteLLM と同じく、単語ごとの Chat Completions のチャンクにしてから Responses API のブリッジに通して返します。このときは `x-litellm-response-cost` ヘッダは付かず、ログの内訳には割引と上乗せの項目も入ります。
  - Messages API は保存したイベントを返します。`message_start` のモデル名だけクライアントが指定したものに替え、出力が出るまでの ping を先に送ります。
- ヘッダは `x-litellm-response-cost: 0.0` とストリームの内訳（すべて `0.0`）、`x-litellm-cache-key` です。
- イベントの中の `usage.cost` には、LiteLLM と同じくプロバイダが答えていたらかかった額が入ります。
- post-call のガードレールは、プロバイダのストリームと同じく組み立てた応答を確かめ、ブロックするとその応答を返します。

## 対応していないもの

- セマンティックキャッシュ（`redis-semantic`・`qdrant-semantic` など）と、`s3`・`gcs`・`azure-blob`・`disk`。起動時のエラーです。
- 仮想キーやチームの設定にある `cache`・`allowed_cache_controls`・`cache_params`。
- `router_settings.caching_groups`。
- 埋め込み・文字起こし・rerank など、このプロキシにない呼び出し。
