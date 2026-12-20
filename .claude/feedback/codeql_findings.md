---
name: codeql_findings
description: CodeQL の指摘を「誤検知」として残さず、必ずコードで直す。
type: feedback
count: 3
enforce:
  - event: pre_bash
    when: 'code-scanning/alerts.*dismiss'
    message: 'CodeQL の指摘は dismiss しない。CodeQL が追える形（マスク・除外を値の取り出し時に行うなど）にコードを直す。'
    severity: deny
---

CodeQL の指摘は必ずコードを直して消す。「誤検知なので dismiss してください」とユーザーに頼んで終わりにしない。

**言い訳:** LiteLLM と同じ挙動で、マスクもしているので、CodeQL が追えていないだけだと考えた。
**Pointer:** 挙動が正しくても、CodeQL が追える形に書き直せば指摘は消せる。それをせずにユーザーに判断を回すのは手抜き。

**Why:** ユーザーが「CodeQL の指摘はかならず修正しろ」と指示した（PR #49 の clear-text-logging の指摘で、dismiss を提案したとき）。

**How to apply:** PR の CodeQL チェックが失敗したら、ローカルで CodeQL を回して（`codeql database create` → `database analyze` の該当クエリ）source → sink の経路を確認し、LiteLLM の挙動は変えずに経路を断つ。修正後にローカルでも指摘が消えたことを確かめてから push する。どうしても直せないときだけ、理由と選択肢を添えてユーザーに相談する。
