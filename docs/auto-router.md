# 自動ルーター（complexity router）

リクエストの難しさを見て、軽いものは安いモデルへ、重いものは強いモデルへ振り分けます。LiteLLM 1.113.0 の complexity router（`auto_router/complexity_router`）を移植したものです。

難しさの判定（分類器）は 2 通りです。

- **Jev**（`classifier_type: jev`）: 会話から作った文書を TypeSafe の Jev（System One）に送り、`tier` という `choice` の問いに答えさせます（[System One（Jev）](systemone.md)）。クライアントの `typesafe-danger-zone-*` ヘッダーは分類の呼び出しには送らず、デプロイメントに設定したヘッダーだけを送ります。LiteLLM と同じです。
- **ヒューリスティック**（`classifier_type: heuristic`、既定）: 文字数やキーワードから点数を付ける、LiteLLM と同じ規則の判定です。外へは何も送りません。Jev が失敗したときの代わりにも使います。

## 設定

自動ルーターは、`litellm_params.model` が `auto_router/complexity_router` のデプロイメントです。クライアントはその `model_name`（下の例では `smart`）を指定します。

```yaml
model_list:
  - model_name: smart
    litellm_params:
      model: auto_router/complexity_router
      complexity_router_config:
        classifier_type: jev
        opensource_classifier_config:
          deployment_name: jev            # model_list の typesafe か localjev のモデルグループ
        tiers:
          SIMPLE: gpt-mini
          MEDIUM: gpt-standard
          COMPLEX: claude-sonnet
          REASONING: claude-opus
        context_compaction: false         # 必須（下の「対応していないもの」）
      complexity_router_default_model: gpt-standard

  - model_name: jev
    litellm_params:
      model: typesafe/jev-latest
      api_key: os.environ/TYPESAFE_API_KEY
  - model_name: gpt-mini
    litellm_params: {model: openai/gpt-4o-mini}
  # gpt-standard・claude-sonnet・claude-opus も同じように書きます
```

- `tiers` は段階（`SIMPLE`・`MEDIUM`・`COMPLEX`・`REASONING`、`enable_non_reasoning_tier: true` なら `NON_REASONING` も）ごとの送り先のモデルグループです。値には次のどれも書けます。
  - モデルグループの名前
  - その一覧（呼び出しごとにランダムに 1 つ選びます）
  - `{model_name: ..., litellm_params: {...}}` の一覧（その段階で呼び出しに上書きするパラメーター。`reasoning_effort` など）
- `tier_definitions` と `fallback_tier` で、独自の段階を 2〜8 個定義することもできます。独自の段階の名前は `tier_definitions` に書きます。
- `tier_labels` で、Jev に見せる組み込みの段階の名前を変えられます。組み込みの段階にだけ使えます。`tier_definitions` と空でない `tier_labels` を両方書くと、LiteLLM と同じく起動時に拒みます。
- `complexity_router_default_model` は、判定できなかったときの送り先です。省略すると LiteLLM と同じ規則で決まります。
- `classifier_type` は `jev`・`oss_classifier`（同じもの）・`heuristic` です。`jev` の設定は `opensource_classifier_config`、または別名の `jev_classifier_config` に書きます。
- 設定の検査は LiteLLM と同じです。LiteLLM が起動時に拒む設定は、meteor-llm も起動時に拒みます。

### Jev の呼び先

`opensource_classifier_config` の書き方は 2 通りです。

**モデルグループを使う**（`deployment_name`）: `model_list` の `typesafe/...` か `localjev/...` のモデルグループに、System One の呼び出しを送ります。

- 呼び出しは、そのモデルグループのデプロイメントの設定（キー・`api_base`・`extra_headers`）とルーターを通ります。
- `localjev` なら、Jev の問いに chat のモデルが答えます。
- `api_key`・`api_base` は書けません（LiteLLM と同じ）。

**TypeSafe を直接呼ぶ**: `deployment_name` を書かずに、`api_key`・`api_base` を書きます。

- `api_key` を省略すると `TYPESAFE_API_KEY` を使います。どちらもなければ起動時のエラーです。
- `api_base` を省略すると `TYPESAFE_API_BASE`、それもなければ `https://api.typesafe.ai` です。
- `api_base` を書くなら `api_key` も必要です。環境変数のキーを、設定で選んだ別のホストへ送らないためで、LiteLLM と同じです。

どちらでも書ける項目は次のとおりです。

| 項目 | 既定値 | 意味 |
| --- | --- | --- |
| `model` | `jev-latest` | System One のボディの `model` |
| `timeout_ms` | `3000` | 分類のタイムアウト。リトライはしません |
| `instructions` | LiteLLM の既定の指示 | `tier` の問いの指示 |
| `circuit_breaker_enabled` | `true` | タイムアウトの後、しばらく Jev を呼びません。その間は分類に失敗したときと同じく、`classifier_fallback` と `fallback_tier` に従って送ります（既定ではヒューリスティックで判定、`classifier_fallback: default_model` なら `complexity_router_default_model`、独自の段階なら `fallback_tier`） |
| `circuit_breaker_cooldown_seconds` | `30` | その時間 |

## 呼び出しの流れ

自動ルーターは、Responses API・Messages API・Chat Completions API のどれからも呼べます。

1. 会話から、最後の人間の発言を取り出します。ツールの出力や `<system-reminder>` は除きます。
2. Jev に送る文書を作ります。システムプロンプト、直近の発言（既定で 3 つまで）、会話の大きさ、最後の発言の順です。Jev の入力の上限に収まるように、LiteLLM と同じ規則で切り詰めます。
   - システムプロンプトは、会話の中の `role: system` のメッセージです。Messages API のトップレベルの `system` は会話に入らないので、Jev には見せません。
   - User-Agent が Claude Code（`claude-cli/`・`claude-code/`）なら、システムプロンプトは見せません。中身が作業環境の説明だからです。
3. Jev の答え（`choice`）を段階に戻します。最後の発言にエスカレーションのキーワードがあれば 1 段階上げます。
   - キーワードは `escalation_keywords` で決めます。省略するか `null` を書くと、既定の `LITELLM ESCALATE` です。書くと既定の代わりに書いたものだけで判定し、`[]` なら上げません。大文字と小文字は区別します。
   - 各キーワードは前後の空白を除いて使い、空になったものは捨てます。`[" UP "]` は `UP` と同じ、`[" "]` は `[]` と同じです。
   - `tier_definitions` で独自の段階を定義したときは、段階の順番がないので上げません。空でないキーワードを 1 つでも書くと、起動時のエラーです。
4. その段階のモデルグループに、元のリクエストを送ります。

次のリクエストは Jev を呼ばずに振り分けます。

- **タイトルや要約を作るだけのもの**: Claude Code の `X-Claude-Code-Request-Class: auxiliary` などです。`route_housekeeping_to_cheapest_tier`（既定 `true`）のときだけで、段階の順で最初の、モデルがある段階を選びます。組み込みの段階は `NON_REASONING`（有効なとき）・`SIMPLE`・`MEDIUM`・`COMPLEX`・`REASONING` の順、独自の段階は `tier_definitions` に書いた順です。モデルの料金は比べません。
  - 選んだ段階にも、上の 3. と同じエスカレーションがかかります。たとえばキーワードが既定のままなら、最後の発言に `LITELLM ESCALATE` があると、`SIMPLE` を選んだあと `MEDIUM` に上げます。
  - Jev を呼ばないのは、モデルがある段階が見つかったときだけです。見つからないとき（`tiers: {}` で `complexity_router_default_model` だけを設定したときなど）は、ほかのリクエストと同じく分類します（`jev` なら Jev を呼びます）。
  - `false` なら、ほかのリクエストと同じく分類します（`jev` なら Jev を呼びます）。
- **人間の発言がないもの**: `complexity_router_default_model` へ送ります。

### Jev が失敗したとき

タイムアウト・エラー応答・知らない段階の答えは、ヒューリスティックで判定し直します（`classifier_fallback: heuristic`、既定）。`classifier_fallback: default_model` なら `complexity_router_default_model` へ送ります。

`tier_definitions` で独自の段階を定義したときは、ヒューリスティックを使わずに `fallback_tier`（必須）の段階へ送ります。`classifier_fallback: default_model` とは一緒に使えません。

### 送り先の呼び出し

- **出力の上限**: 送り先のモデルの上限で置き換えます（`max_tokens_from_tier_model: true`、既定）。たとえばクライアントが `max_tokens: 100` を送っても、送り先のモデルの上限が 4096 なら 4096 で呼びます。
  - 上限は、そのモデルグループのデプロイメントの `model_info.max_output_tokens`、なければコストマップの値の最小です。どれか 1 つのデプロイメントにもなければ、置き換えません。
  - Responses API では `max_output_tokens` です。
  - `max_tokens_from_tier_model: clamp` なら、クライアントの値と上限の小さい方です。`false` なら置き換えません。
  - `tiers` のエントリーの `litellm_params` に出力の上限（`max_tokens` など）があれば、`max_tokens_from_tier_model` の設定によらず、その値で呼びます。たとえば段階が `max_tokens: 4096` なら、クライアントが `100` を送っても、`clamp` でも 4096 です。
- **段階のパラメーター**: `reasoning_effort` があれば、クライアントの `thinking`・`output_config.effort`・`reasoning.effort` を外します。
- **リトライ・フォールバック**: 送り先のモデルグループのフォールバックの設定に従います（[ルーター](router.md)）。送り先のモデルグループ自身はリトライしません。デプロイメントがいくつあっても、`num_retries` やリトライポリシーを指定しても同じです。リトライするのはフォールバック先のモデルグループだけです。送り先のデプロイメントに `order` があるときは、次の `order` へ移るのがフォールバックの 1 段なので、そこからはリトライします。LiteLLM と同じです。
  - フォールバック先は、送り先のモデルグループの名前で探します。なければクライアントが指定した名前（`smart`）、最後に `*` です。
- **フォールバック先に送るパラメーター**: 失敗した送り先と同じリクエストを使います。LiteLLM と同じです。次の `order` へ移るときも同じです。
  - 出力の上限だけは、クライアントが送った値に戻します。クライアントが `max_tokens: 20` を送り、送り先を 4096 で呼んで失敗したら、フォールバック先は 20 で呼びます。クライアントが上限を送っていなければ、フォールバック先にも送りません。戻す値は整数にします（`"30"` は 30）。数として読めない値と負の値は送りません。
  - 段階のほかのパラメーター（`temperature`・`reasoning_effort` など）は残ります。`reasoning_effort` のために外した、クライアントの `thinking` などは戻しません。
  - フォールバックの設定にパラメーターを書いたときは、その値が優先です。
  - 始まったストリームが失敗して移るときは、上限を戻しません。送り先と同じ上限（文章の途中から続けるときは、出力済みの分を引いた値）で呼びます。Chat Completions で最初のイベントより前に失敗したときは、始まっていないものとして扱い、上限を戻します。
  - フォールバック先で始まったストリームが失敗したときは、送り先のモデルグループの名前で書いたフォールバックの残りへは移りません。次に使うのは、失敗したフォールバック先の名前か、クライアントが指定した名前（`smart`）で書いたフォールバックです。
- **フォールバック先が自動ルーターのとき**: そのルーターがもう一度判定し、選んだ段階のモデルグループへ送ります。出力の上限は、クライアントが送った値をもとに決め直します。前の段階のほかのパラメーターは残り、その上に新しい段階のパラメーターを重ねます。
  - このルーターの送り先もリトライしません。送り先が失敗したときのフォールバック先は、そのモデルグループの名前、クライアントが指定した名前、このルーターの名前の順に探します。
  - 始まったストリームが失敗して移るときは、自動ルーターには送れません。次のフォールバック先へ移ります。

## クライアントに返すもの

- 応答の `model` は、クライアントが指定した名前（`smart`）です。ストリームのチャンクも同じです。応答キャッシュから返すときも同じです。
  - `return_raw_model_name: true` なら、応答はプロバイダーが答えたモデルの名前（`gpt-4o-2024-08-06` など）、ストリームのチャンクはデプロイメントのモデルの名前（プレフィックスなし）のままにします。
  - 送り先のモデルグループのフォールバック（[ルーター](router.md)）が応答したときは、`return_raw_model_name: false` でも `smart` に戻しません。応答はプロバイダーが答えたモデルの名前、ストリームのチャンクはフォールバック先のモデルグループの名前です。LiteLLM と同じです。応答の `model` を見るクライアントは、この場合を考えに入れてください。
- 次のヘッダーを付けます。フォールバックが応答したとき（リトライの余地が残っていて、ルーターが応答を返す前にストリームが始まったときも含みます）と、呼び出しが失敗したときは、`x-litellm-classifier-cost` だけを付けます。LiteLLM と同じです。
  - フォールバック先も自動ルーターなら、そのルーターの判定のヘッダーを付けます。`x-litellm-classifier-cost` は、最初のルーターの Jev の呼び出しのコストだけです。
  - 始まったストリームが失敗してフォールバックが応答したときは、最初の判定のヘッダーを付けたままにします。どのフォールバックも応答せず、Messages API がエラーを返すときも同じです。

| ヘッダー | 値 |
| --- | --- |
| `x-litellm-complexity-router-tier` | 選んだ段階。人間の発言がないときと、`classifier_fallback: default_model` で送ったときはなし。`tiers` にない段階を選んで `complexity_router_default_model` へ送ったときは、その段階 |
| `x-litellm-complexity-router-cause` | 選んだ理由（`jev_classifier`・`heuristic_scorer`・`housekeeping`・`default_fallback` など） |
| `x-litellm-complexity-router-score` | ヒューリスティックの点数（ヒューリスティックで判定したときだけ） |
| `x-litellm-complexity-router-reasoning-effort` | 段階のパラメーターの `reasoning_effort` |
| `x-litellm-classifier-cost` | Jev の呼び出しのコスト |

## ログとコスト

- 送り先の呼び出しのログは、`model_group` が自動ルーターの名前（`smart`）で、`metadata.routing_decision` に判定の中身（段階・理由・Jev の答え・確率など）が入ります。
  - 送り先のモデルグループで失敗した呼び出しのログも同じです。フォールバックが応答したときのログは、`model_group` がフォールバック先のモデルグループの名前で、`metadata.routing_decision` は `null` です。フォールバック先も自動ルーターなら、`model_group` はそのルーターの名前で、`metadata.routing_decision` はそのルーターの判定です。始まったストリームが失敗して移ったときは、最初の判定が残ります。LiteLLM と同じです。
  - `model_parameters` には、その呼び出しで送ったパラメーターが入ります。フォールバックの設定に書いたパラメーターも入りますが、`api_key` やヘッダーなど、モデルのパラメーターでないものは残しません。
- コストは、プロバイダーが答えたモデルの料金で計算します。
- Jev の呼び出しは、送り先の呼び出しとは別のログになります。`call_type` は `adecisions`、`model_group` は自動ルーターの名前、`trace_id` は送り先の呼び出しと同じです。
  - デプロイメントを使わずに TypeSafe を直接呼んで成功したときは、LiteLLM のパススルーのログと同じく `call_type` が空です。Jev の呼び出しと送り先の呼び出しは `model_group` も `trace_id` も同じなので、この 2 つだけでは見分けられません。同じ `trace_id` で `model_group` が自動ルーターの名前の行のうち、`metadata.routing_decision` が入っている行が送り先の呼び出しで、`null` の行が Jev の呼び出しです。フォールバックが応答した行も `routing_decision` は `null` ですが、`model_group` はフォールバック先のモデルグループの名前なので、Jev の行とは別に扱えます。
  - フォールバック先の自動ルーターが Jev を呼んだときのログは、`model_group` がクライアントの指定した名前で、`model` と `model_id` は、最初のモデルグループで最後に試したデプロイメントのものです（1 つも試していなければ Jev のデプロイメント）。LiteLLM と同じです。
- Jev の呼び出しのコストは、送り先の呼び出しのコストには足しません。同じキーで別に請求します。LiteLLM と同じです。
- Jev の呼び出しには、予算の検査・ガードレール・応答キャッシュをかけません。

## LiteLLM との違い

### 対応していないもの

次の設定は、有効にすると起動時に拒みます。黙って違う振り分けをしないためです。

- `context_compaction`: LiteLLM では既定で有効なので、`context_compaction: false` を必ず書いてください。会話が長いときに古い履歴を要約する機能です。
- `adaptive`・`plugins`・`keyword_tier_rules`・`semantic_keyword_matching`・`plan_mode_min_tier`・`stall_escalation_enabled`
- `enable_context_window_escalation`・`modality_routing`・`cache_aware_routing`
- `session_affinity`・`classification_mode: user_turn`・`custom_dimensions`
- `classifier_plugin`・`local_heuristic`・`llm_v2_config`・`capability_classifier_config`・`heuristic_first_max_tier`
- `opensource_classifier_config.provider` の `laya`・`bespoke`・`databricks`（`jev` だけです）
- `classifier_type` の `jev`・`oss_classifier`・`heuristic` 以外（`llm` など）
- `auto_router/` の `complexity_router` 以外（`semantic_router` など）

次のものは移植していません。設定は受け付けますが、何もしません。

- 送り先が使えないとき、同じ段階のほかのモデルや `complexity_router_default_model` へ移す処理（LiteLLM のヘルスチェック）
- `deployment_affinity`（セッションごとに送り先を固定する機能）
- Claude Code のサブエージェントの呼び出しを、同じセッションの自動ルーターに送る処理
- `routing_decision` の `savings_baseline_*`・`router_config_id`・`router_config_fingerprint`

### 振る舞いの違い

- 会話を読み取れないリクエスト（`input` も `messages` もないものなど）は、400 で返します。LiteLLM はこのリクエストを振り分けません。
- 段階のパラメーターのうち送り先のプロバイダーが受け付けないものを、LiteLLM は送る前に外します。meteor-llm は外しません（`drop_params` で扱ってください）。
- 段階のパラメーターの `reasoning_effort` を、Messages API と Responses API の呼び出しでは変換しません。LiteLLM は、Anthropic へ送るときは `thinking`、OpenAI の Responses API へ送るときは `reasoning.effort` に変えます。meteor-llm では、Chat Completions の呼び出しだけで使ってください。
- Messages API から OpenAI の段階に送った呼び出しのログは、ほかの変換される呼び出しと同じく、クライアントが送ったパラメーターで残します（[API 形式の相互変換](api-translation.md)）。
