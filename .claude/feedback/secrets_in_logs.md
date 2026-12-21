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

**How to apply:** ログやコールバックに値を渡すコードで、名前に token・key・secret・auth・password・cookie・credential を含む値を見たら、LiteLLM が伏せていなくても伏せる。そのうえで compat の既知の差分（known_test.go）に理由を書いて登録し、ドキュメントの「LiteLLM との差分」に書く。秘密かどうか迷う値は、互換を理由に出したままにせず、ユーザーに聞く。
