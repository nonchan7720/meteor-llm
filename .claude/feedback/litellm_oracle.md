---
name: litellm_oracle
description: LiteLLM をオラクルとして扱い、機能の挙動は一切ずらさない。ずれてよいのは言語仕様（Python と Go の違い）だけ。
type: feedback
count: 1
enforce:
  - event: pre_bash
    when: '(^|[;&|]\s*)git\s+push\b'
    check: '! git diff origin/main...HEAD -- test/compat/known_test.go 2>/dev/null | grep -qE "^\+\s*reason:"'
    message: 'known_test.go に既知の差分を足している。LiteLLM とずれてよいのは言語仕様だけ。挙動を LiteLLM に合わせて差分を消す。言語仕様による差分だと考えるなら、理由を添えてユーザーに質問する。'
---

LiteLLM はオラクル。meteor-llm の機能としての挙動（レスポンス、stream のイベント、ヘッダー、ステータス、ルーティング・リトライ・フォールバック、ログの payload、コスト）は LiteLLM と同じにする。ずれてよいのは言語仕様だけ（Python の traceback の文面、JSON が持てない NaN のような Python だけの値、プロセスごとに変わる乱数やハッシュの id）。

**言い訳:** 実装に手間がかかる、meteor-llm には意味がない、と考えた挙動を「既知の差分」として known_test.go に入れて済ませた。compat のケースがない経路は LiteLLM と照らさずに実装した。
**Pointer:** 「意味がない」はこちらの判断で、クライアントやログを読む側からは同じ挙動に見えなければならない。ケースがない経路は、実装する前に compat で LiteLLM の挙動を確かめれば、レビューで指摘される前にずれを見つけられる。

**Why:** ユーザーが「Litellmはオラクルとして扱い、ズレは許さない。ズレていいのは言語仕様だけです 機能としての挙動はズラすな」と指示した（PR #61 のレビューで、キャッシュ再生のツール呼び出しの欠落、response.id の形式、出力前に失敗した stream の再試行が、LiteLLM とずれていると指摘されたとき）。

**How to apply:**
- 挙動を実装・変更するときは、その経路の compat ケースを先に足し、LiteLLM の挙動を確かめてから実装する。ケースのない分岐（失敗の種類、値の型、stream と非 stream、キャッシュのヒットとミス）も試す。
- known_test.go と compat の `allow` に差分を足さない。言語仕様による差分だと考えるときだけ、理由を添えてユーザーに質問する。
- 既にある既知の差分も、言語仕様によるもの以外は直す対象として扱う。
- 例外はユーザーが決めた次のものだけ（2026-12 の棚卸しで確認）。これ以外の差分は直す。
  - セキュリティと漏えいのリスク全般。LiteLLM に穴や漏れがあっても、同じにはしない（ユーザーの指示「セキュリティ、漏洩リスクは起こさない」）。例: ガードレールが伏せ字にした文章はログでも伏せ字のまま、ブロックした文章はログに出さず DB に暗号化して残す、プロバイダーの違う認証情報（`azure_ad_token` など）を送らない、ヘッダーの値や URL の認証情報を出さない、応答 ID の持ち主の確認の穴を塞ぐ、ガードレールが LiteLLM より広く検査する範囲を狭めない。
  - 仮想キーごとのキャッシュ、秘密情報（トークン・キー・パスワード・cookie）をログに出さないこと、キャッシュヒットへの倍率での請求。
  - meteor-llm が意図して変えてきた挙動: Messages stream が error で終わったときに失敗として記録する、キーで断った呼び出しの失敗ログに送信元の情報を載せる、System One の `stream: true` を記録して課金する、Bedrock の API キーを http の送り先に送らない、`headers` の無い `generic_api` を使う、クライアントが切断しても上流を最後まで読んで課金する、`disable_exception_on_block` のブロックを成功として記録する。
- `previous_response_id` を元のデプロイメントに固定するのは、LiteLLM と同じく `responses_api_deployment_check` が有効なときだけにする（以前の「常に固定する」は例外にしない）。
- LiteLLM のバグは報告しない（LiteLLM のリポジトリにも、ユーザーへの報告や PR の本文にも書かない）。
- 新しい例外が要りそうなときは、実装する前にユーザーに質問する。
