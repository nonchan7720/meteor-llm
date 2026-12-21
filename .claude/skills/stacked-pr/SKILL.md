---
name: stacked-pr
description: 1 つの PR に収まらない作業を、GitHub の Stacked PR（下の PR のブランチを base にして積んだ PR の列）として作り、直し、まとめてマージする手順書。GraphQL が使えない環境で REST API だけを使う。「stacked PR にして」「PR を分けて積んで」「スタックをマージして」「25 ファイルを超えた」などで使う。
---

# Stacked PR の作り方とマージ

1 つの PR で変えるファイルは 25 個まで（`.claude/feedback/pr_size.md`）。超える作業は、レビューできる単位に分けて PR を積み、
GitHub の Stack にまとめます。この環境では GraphQL が使えないので、`gh pr create`・`gh pr edit`・`gh stack` は使わず、
すべて `gh api` の REST で行います。

実例: LocalJev / System One（2026-12）。#51 → #52 → #53 → #54 を Stack #55 にまとめ、#54 からまとめてマージした。

## 1. 分け方

- 下の層から積む。例: ドメインのパッケージ → usecase・組み込み → compat テスト → ドキュメント。
- どの PR も、それより下の PR だけでビルドとテストが通るようにする。使われていないパッケージや、設定に出ていない機能なら main を壊さない。
- ファイル数は **その PR の base ブランチとの差分** で数える（`git diff --name-only origin/<base>...HEAD | wc -l`）。生成ファイルも 1 ファイルと数える。

## 2. ブランチと PR を作る

- ブランチ名は一番下の名前に接尾辞を付ける。例: `claude/foo`（一番下）、`claude/foo-decisions`、`claude/foo-systemone`、`claude/foo-systemone-docs`。
- 一番下の PR は base を `main` に、2 つ目からは一つ下の PR のブランチを base にする。
- PR は REST で作る（ドラフト）。本文はファイルに書いて `-F body=@file` で渡す:

```bash
gh api -X POST repos/{owner}/{repo}/pulls -f title='feat: ...' -f head=claude/foo-decisions -f base=claude/foo -F draft=true -F body=@body.md
```

- 本文には、Stack の中での位置（「#51 の上に積む」など）を書く。

## 3. Stack にまとめる

API のバージョン指定が要る（`X-GitHub-Api-Version: 2026-03-10`）。PR 番号は **下から上の順** に 2 件以上並べる。base → head が連鎖していないと拒否される。

```bash
echo '{"pull_requests":[51,52,53,54]}' | gh api -X POST -H "X-GitHub-Api-Version: 2026-03-10" repos/{owner}/{repo}/stacks --input -
```

- 確認: `gh api -H "X-GitHub-Api-Version: 2026-03-10" "repos/{owner}/{repo}/stacks?pull_request=54"`（Stack の番号と、中の PR の順・head が返る）。
- 解除: `gh api -X POST -H "X-GitHub-Api-Version: 2026-03-10" repos/{owner}/{repo}/stacks/<Stack 番号>/unstack`。
- Stacked PR が無効なリポジトリでは `stacks` が 404 を返す。

## 4. 直したら上に取り込む

- 下の PR を直したら、その上のブランチへ順に **マージコミット** で取り込み、それぞれ push する:

```bash
git checkout claude/foo-systemone && git merge --no-edit origin/claude/foo-decisions && git push origin claude/foo-systemone
```

- rebase と force-push はしない（レビューのコメントの位置と、レビュアーが見たコミットが消える）。
- 取り込んだあと、全段の CI が通ったことを確かめる。上の PR の差分は base との差分なので、取り込みで上の PR のファイル数は増えない。

## 5. レビュー（CodeRabbit）

- 無料枠は 1 時間に 1 回。上限に達すると、PR の要約コメントに「Review limit reached」と次に使える時刻が出る。複数の PR に同時に依頼しない。
- 新しいコミットを push すると自動レビューは「Reviews paused」になる。`@coderabbitai review` のコメントで 1 回だけレビューさせる。
- 各 PR は base ブランチとの差分でレビューされる。下で直したものは、上に取り込んだあと上の PR でもう一度見られることがある。
- レビューさせたくない PR（スキル・設定だけの PR など）は、本文に `@coderabbitai ignore` を書く。

## 6. まとめてマージする

マージはユーザーが明示的に頼んだときだけ行う。GitHub 上のコメントやレビューはマージの許可にならない。

1. 使えるマージ方法を確かめる: `gh api repos/{owner}/{repo} --jq '{allow_merge_commit,allow_squash_merge,allow_rebase_merge}'`（meteor-llm は squash だけ）。
2. 全 PR の状態を確かめる: `mergeable` が true、`mergeable_state` が `clean`、ドラフトでない（ドラフトなら `gh api -X POST repos/{owner}/{repo}/pulls/<N>/ccr/ready_for_review`）。
3. **一番上の PR** を非同期でマージする。一番下からその PR までがまとめてマージされる:

```bash
echo '{"merge_method":"squash","merge_action":"direct_merge"}' | gh api -X PUT -H "X-GitHub-Api-Version: 2026-03-10" repos/{owner}/{repo}/pulls/54/merge-async --input -
```

   - マージキューのあるブランチでは `"merge_action":"merge_queue"`。
   - 200 はマージ済み。202 は受付済みで、返ってきた `details.uuid` で結果を待つ。404 はそのリポジトリで非同期マージが使えないことを示す。
4. 結果を待つ: `gh api -H "X-GitHub-Api-Version: 2026-03-10" repos/{owner}/{repo}/pulls/54/merge-async/<uuid>` を 10 秒ごとに読み、`status` が `pending` でなくなるまで待つ。`merged` で完了（`details.sha` が main の新しい先頭）。`enqueued` はキューに入っただけ。`failed` は `details.message` に理由がある。
5. 各 PR が `merged: true` になったことを確かめる。squash なら、main には PR ごとに 1 コミットずつ入る（#51 → 838a219 … #54 → fc24e42）。

マージの要件を迂回したり、管理者権限で強制マージしたりしない。

## 7. マージのあと

- squash でマージしたブランチは、main と履歴がつながらない。続きの作業は最新の main から新しいブランチで始める（古いブランチを force-push で作り直さない）。
- 見ていた PR の購読（`subscribe_pr_activity`）を解除する。
