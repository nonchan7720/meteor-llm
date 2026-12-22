---
name: secrets_in_logs
description: トークンや鍵をログに出さない。LiteLLM がそのまま出していても合わせない。
type: feedback
count: 1
---

認証に使う値（トークン・API キー・パスワード・Cookie など）は、ログ・コールバック・メトリクスに平文で出さない。LiteLLM がそのまま出していても、そこだけは LiteLLM に合わせずに伏せる。

**言い訳:** LiteLLM との互換を最優先にしていて、LiteLLM が `X-Auth-Token` をそのままログに出すので、それに合わせて「変えません」と答えた（PR #58 の CodeRabbit の指摘）。
**Pointer:** 互換は挙動の正しさのためのもので、秘密を漏らす挙動まで写す理由にはならない。

**Why:** ユーザーが「トークンがログに出ていいわけないやろ」と指示した。

**How to apply:** ログやコールバックに値を渡すコードで、認証に使う値（名前が token・secret・password・auth・credential・API キー・cookie を表すヘッダーや設定）を見たら、LiteLLM が伏せていなくても伏せる。ただし `prompt_tokens`・`completion_tokens`・`max_tokens` のような件数や上限は秘密ではないので伏せない（名前は語の単位で見る）。そのうえで compat の既知の差分（known_test.go）に、meteor-llm 側の値が伏せ字のときだけ許す形で理由を書いて登録し、ドキュメントの「LiteLLM との差分」に書く。秘密かどうか迷う値は、互換を理由に出したままにせず、ユーザーに聞く。
