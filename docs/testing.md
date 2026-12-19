# テスト

## LiteLLM との互換性の検証

`mise run test:compat`（CI の `compat` ジョブ）は、LiteLLM の公式コンテナイメージ（v1.113.0、digest で固定）と meteor-llm を同じ設定ファイルで起動し、それぞれを別のモック上流の前に置いて検証します。時間を短くするため、次のように並列に実行します。

- 各ケースは、LiteLLM と meteor-llm に同時に送ります。
- データベースも Redis も使わないテストには、LiteLLM と meteor-llm の組を 2 組起動し、空いている組で実行します。
- キーのテストと Redis 共有のテストは、それぞれ自分の組で、ほかのテストと同時に実行します。

Redis を共有する組（`TestRouterSharesRedis`）は 1 つの Redis につなぎ、どちらの向きでも次のことを確かめます。一方が外したデプロイメントを他方も呼ばないこと。`least-busy` で一方が処理中のデプロイメントを他方が避けること。`usage-based-routing-v2` で一方が rpm を使い切ったデプロイメントを他方が呼ばないこと。`latency-based-routing` で他方が一方の記録から始めること。また、両方が数えた失敗が 1 つの `allowed_fails` に足されることも確かめます。

- **差分テスト**（`test/compat`）: 同じリクエストを両方に送り、上流が受け取ったリクエスト（パス・ヘッダ・ボディ）、クライアントへの応答（ステータス・ヘッダ・ボディ・ストリームのイベント列）、generic_api コールバックが送ったログを比較します。呼び出しごとに変わる値（ID・時刻）は型だけを比べます。エラーの文面（`error.message` とログの `error_str` など）も型だけを比べます。エラーの種類（`type` / `code`）とステータスは LiteLLM と同じにしますが、文面は Python の例外の文面をなぞらず meteor-llm の言葉で書くためです。
- **変換のユニットテスト**（`pkg/domain/translate/*`）: LiteLLM のコードを公式イメージの中で動かして記録したゴールデン（`testdata/gen`）と、変換結果を比べます。失敗するケースでは、ステータス・例外クラス・ログの `normalized_error` が LiteLLM と同じかを比べます。meteor-llm の文面は `testdata/messages.golden.json` と比べます（そのパッケージで `go test -update` を実行すると書き直します）。Python や LiteLLM の例外の文面（`litellm.BadRequestError:` や `'dict' object has no attribute` など）が残っていないことも検査します。
- **公式 SDK のテスト**（`test/sdk`）: OpenAI と Anthropic の公式 Python SDK を両方のプロキシに向け、通常の応答・ストリーム・ツール呼び出し・形式の相互変換・エラーを SDK が正しく解釈できるかを確かめます。

分かっている差分は `test/compat/known_test.go`（SDK テストは `test/sdk/conftest.py` の `KNOWN`）に理由付きで列挙しています。新しい差分が出るとテストが失敗し、直った差分が一覧に残っていても失敗します。

## 実モデルでの検証

`mise run test:live`（CI の `live` ジョブ。毎週日曜の定期実行もあります）は、本物のモデルに API キーなしで通信して確かめます（`test/live`）。

- 上流は [freellmpool](https://pypi.org/project/freellmpool/)（`test/live/pool`、バージョンとハッシュを `uv.lock` で固定）です。無料の LLM プロバイダをまとめて 1 つの OpenAI 互換エンドポイントにします。モデルは既定で `kilo/openrouter/free` で、`METEOR_LIVE_MODEL` で変えられます。
- meteor-llm を仮想キー付きで起動し、Responses API（通常・ストリーム・ツール呼び出しとその結果を返す 2 往復）と、Messages API を Responses に相互変換する 3 種（通常・ストリーム・ツール）を送ります。generic_api コールバックが仮想キーの alias と user で記録することも確かめます。
- [Codex CLI](https://github.com/openai/codex)（`test/live/codex`、`package-lock.json` で固定）を meteor-llm に向け、シェルのツールでファイルを読み書きする複数ターンのタスクを実行させ、最後の返答（`--output-last-message`）とできたファイルを確かめます（このプロバイダでは Codex はパッチのツールを出さないため、ファイルはシェルで書かれます）。freellmpool の Responses API は function 型のツールしか受け付けないため、Codex の Web 検索とサブエージェントは無効にしています。
- [Claude Code](https://www.npmjs.com/package/@anthropic-ai/claude-code)（`test/live/claude`、`package-lock.json` で固定）も同じように、Codex と同じタスクを `claude --print` で実行させ、最後の返答（`--output-format json` の `result`）とできたファイルを確かめます。Claude Code は Messages API を呼ぶので、meteor-llm が無料のモデルの Responses API に相互変換します。認証は Claude Agent SDK と同じく仮想キーを `x-api-key`（`ANTHROPIC_API_KEY`）で送ります。無料のモデルでも扱えるように組み込みのツールは `Bash`・`Read`・`Write` に絞り、補助の呼び出しに使う小さいモデル（`ANTHROPIC_DEFAULT_HAIKU_MODEL`）も同じモデルにします。テストを Claude Code の中で実行しても、その Claude Code の認証や設定が使われないように、`ANTHROPIC_*`・`CLAUDE*` の環境変数は引き継ぎません。npm のインストールスクリプトは実行しない（`.npmrc`）ため、ネイティブのバイナリはパッケージのラッパー（`cli-wrapper.cjs`）を node で起動して探させます。
- Bedrock は [MiniStack](https://github.com/ministackorg/ministack)（AWS エミュレータ、digest で固定したコンテナをテストが起動。`METEOR_LIVE_MINISTACK_URL` で起動済みのものも使えます）に送ります。MiniStack の bedrock-runtime は Claude の InvokeModel と Nova の Converse に決まった文面で答え、本物と同じイベントストリーム形式でストリームを返すので、SigV4 で署名した要求・ストリームの変換・コールバックの記録を毎回同じ結果で確かめられます。インターネットは不要で、`mise run test:bedrock`（`METEOR_LIVE_POOL=off` で freellmpool を起動しない）として `mise run ci` にも入っています。[AWS 公式のエミュレータ](https://aws.amazon.com/jp/blogs/news/test-your-applications-against-aws-locally-with-aws-emulator/)は現時点で bedrock-runtime を持たないため使っていません。
- 無料のモデルは毎回違う答えを返し、プロバイダが落ちていることもあります。そのため各リクエストは 3 回まで試します。それでも成功しないとき、freellmpool に直接送った単純なリクエストも失敗するなら上流の障害としてテストを skip し（CI では warning を出します）、直接なら成功するのに meteor-llm 経由で失敗するならテストを失敗させます。毎週の定期実行（`METEOR_LIVE_STRICT=true`）は、プロバイダがなくなったことに気づくためのものなので、skip せずに失敗させます。
