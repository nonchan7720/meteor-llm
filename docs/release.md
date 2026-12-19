# リリース

リリースは [release-please](https://github.com/googleapis/release-please) と [GoReleaser](https://goreleaser.com/) で作ります（`.github/workflows/release.yml`）。

- **リリース PR:** release-please が Conventional Commits の PR タイトル（squash したコミット）からリリース PR を作り、更新し続けます。
- **リリースされるもの:** リリース PR をマージすると、release-please がタグ `vX.Y.Z` と GitHub Release を作ります。GoReleaser がそこにバイナリを付け、イメージを GHCR に push します。
- **開発版:** それ以外の `main` への push ごとに、開発版 `v<最新の版>-dev.g<commit>` をプレリリースとして出します。
- **必要な設定:** ワークフローは GitHub Actions のトークン（`GITHUB_TOKEN`）で動きます。リポジトリの Settings → Actions → General → Workflow permissions で「Allow GitHub Actions to create and approve pull requests」を有効にしてください（release-please がリリース PR を作るため）。
- **リリース PR の CI:** `GITHUB_TOKEN` が作った PR では、GitHub は他のワークフローを起動しません。リリース PR では ci と PR タイトルの検査が自動では走らないので、マージ前に PR を一度 close して reopen して走らせてください。
- **ローカルでの確認:**
  - `mise run release:snapshot`: 公開せずに `dist/` にアーカイブとイメージを作ります（Docker と buildx が必要）。
  - `mise run release:check`: 設定を検査します。
- **ライセンス表記:** `THIRD_PARTY_NOTICES.md` は `mise run licenses` で作り直します。依存を変えたら更新してください（`mise run ci` が古いままなら失敗させます）。LiteLLM のライセンスは `third_party/litellm/LICENSE` に LiteLLM のリポジトリから原文のまま置いてあり、これも同じファイルに入ります。LiteLLM 側でライセンスが変わったら、このファイルを差し替えて作り直してください。
