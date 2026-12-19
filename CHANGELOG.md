# Changelog

## 0.1.0 (2026-12-19)


### Features

* add Azure OpenAI as a provider ([#47](https://github.com/nonchan7720/meteor-llm/issues/47)) ([88ff4ea](https://github.com/nonchan7720/meteor-llm/commit/88ff4ea8752b003b4725016937330dba45458013))
* authenticate virtual keys stored with ent ([#4](https://github.com/nonchan7720/meteor-llm/issues/4)) ([f02038c](https://github.com/nonchan7720/meteor-llm/commit/f02038cd232eb87f314c45c1273b62321a7341f2))
* carry spends through a Redis stream ([#40](https://github.com/nonchan7720/meteor-llm/issues/40)) ([44fa5ba](https://github.com/nonchan7720/meteor-llm/commit/44fa5bae9bd6b5ad951b540cf43aacda6aec5f6c))
* carry spends through Amazon SNS ([#42](https://github.com/nonchan7720/meteor-llm/issues/42)) ([c9721b6](https://github.com/nonchan7720/meteor-llm/commit/c9721b6a6d39360d9ea175579c46e9b10c28b047))
* carry spends through Amazon SQS ([#41](https://github.com/nonchan7720/meteor-llm/issues/41)) ([052d174](https://github.com/nonchan7720/meteor-llm/commit/052d17446f7ac7bb2c0c21ac1be03f57ebf2928b))
* carry spends through Kafka ([#43](https://github.com/nonchan7720/meteor-llm/issues/43)) ([61f3c8b](https://github.com/nonchan7720/meteor-llm/commit/61f3c8b139b5f1e8c3a08a5b858493608f1d29fc))
* drop unsupported params with drop_params, on by default for coding agents ([#16](https://github.com/nonchan7720/meteor-llm/issues/16)) ([6979696](https://github.com/nonchan7720/meteor-llm/commit/6979696dc5c58a8e3ad63d00b9129f95763dfc2f))
* Go port of the LiteLLM proxy, guardrails and callbacks ([#1](https://github.com/nonchan7720/meteor-llm/issues/1)) ([487f849](https://github.com/nonchan7720/meteor-llm/commit/487f8492b550c0989d65da18be7ac39ee648c650))
* manage virtual keys through LiteLLM's /key routes ([#5](https://github.com/nonchan7720/meteor-llm/issues/5)) ([cee4df1](https://github.com/nonchan7720/meteor-llm/commit/cee4df1a64576eb1d73f4204d4b58a6423933ee4))
* pick the least busy deployment and bound calls in flight per deployment ([#24](https://github.com/nonchan7720/meteor-llm/issues/24)) ([79dd039](https://github.com/nonchan7720/meteor-llm/commit/79dd0395e36899dd9b54b4d12115c0f8c88e5310))
* recover streams that fail mid-way ([#28](https://github.com/nonchan7720/meteor-llm/issues/28)) ([32e26f5](https://github.com/nonchan7720/meteor-llm/commit/32e26f5f49146214e1e8acca527c8c6f4cc04024))
* route by latency and by usage per minute ([#25](https://github.com/nonchan7720/meteor-llm/issues/25)) ([73c7258](https://github.com/nonchan7720/meteor-llm/commit/73c7258da32ff196a6c6ee15ad36453f5b0df900))
* route calls across deployments with retries, fallbacks and cooldowns ([#23](https://github.com/nonchan7720/meteor-llm/issues/23)) ([7b65d3c](https://github.com/nonchan7720/meteor-llm/commit/7b65d3ca2ee3b2f39f98126277ca976d5396df76))
* send the Messages API to Claude on AWS Bedrock (InvokeModel) ([#11](https://github.com/nonchan7720/meteor-llm/issues/11)) ([502e563](https://github.com/nonchan7720/meteor-llm/commit/502e5634318be0eb0ee391b66cc5c20d487c3334))
* send the Responses and Messages APIs to AWS Bedrock through Converse ([#12](https://github.com/nonchan7720/meteor-llm/issues/12)) ([767b7d3](https://github.com/nonchan7720/meteor-llm/commit/767b7d38c4a28ede56208405b7cdc89e28c4395e))
* share router cooldowns through Redis ([#26](https://github.com/nonchan7720/meteor-llm/issues/26)) ([0bce71c](https://github.com/nonchan7720/meteor-llm/commit/0bce71c94f4743908af46a4f04de776c77ab646e))
* share routing strategy counts through Redis ([#27](https://github.com/nonchan7720/meteor-llm/issues/27)) ([485f3ca](https://github.com/nonchan7720/meteor-llm/commit/485f3ca4f1f720953e1ee6df7cf37ecc4edabb88))
* ship release binaries and a GHCR image, and print the version ([#34](https://github.com/nonchan7720/meteor-llm/issues/34)) ([1781851](https://github.com/nonchan7720/meteor-llm/commit/1781851263f3d7094ab681ee922995627cb05545))
* stream across the Responses and Messages APIs ([#3](https://github.com/nonchan7720/meteor-llm/issues/3)) ([7e1fcdf](https://github.com/nonchan7720/meteor-llm/commit/7e1fcdf3099c722039becf7087fb2b59317ba05d))
* translate between the Responses and Messages APIs ([#2](https://github.com/nonchan7720/meteor-llm/issues/2)) ([1ff07b8](https://github.com/nonchan7720/meteor-llm/commit/1ff07b85d5fd7579945e55dc7e0d94ca33940a43))
* コスト集計とコストキー単位の上限 ([#39](https://github.com/nonchan7720/meteor-llm/issues/39)) ([0bba3c3](https://github.com/nonchan7720/meteor-llm/commit/0bba3c3f9e31ce300d0d6459881e795ec8c67af4))


### Bug Fixes

* align guardrail logging, image scanning and the logging payload with LiteLLM ([#20](https://github.com/nonchan7720/meteor-llm/issues/20)) ([c911b6a](https://github.com/nonchan7720/meteor-llm/commit/c911b6a06f46435701fd93331a0c89cf7ce2e0bb))
* align proxy error types, stream failure logging and key fallback with LiteLLM ([#18](https://github.com/nonchan7720/meteor-llm/issues/18)) ([5ae717d](https://github.com/nonchan7720/meteor-llm/commit/5ae717d389566abc2288bdbe1ddba34b01eb9169))
* bound each read of an upstream answer and end a broken stream with an error event ([#14](https://github.com/nonchan7720/meteor-llm/issues/14)) ([cc7eaee](https://github.com/nonchan7720/meteor-llm/commit/cc7eaeef3f805071860bc70fca371d6a0a0c7889))
* close the remaining key, config and shutdown review findings ([#19](https://github.com/nonchan7720/meteor-llm/issues/19)) ([41ea3e8](https://github.com/nonchan7720/meteor-llm/commit/41ea3e8d72408e7a814a79cae8e596c5ce5d9302))
* keep a previous_response_id on its deployment only within the model group asked for ([#15](https://github.com/nonchan7720/meteor-llm/issues/15)) ([9d91515](https://github.com/nonchan7720/meteor-llm/commit/9d9151541c72044cde21b5db1933079455586e0b))
* log every compat case as LiteLLM does ([#30](https://github.com/nonchan7720/meteor-llm/issues/30)) ([d771b54](https://github.com/nonchan7720/meteor-llm/commit/d771b543b5178b7402c389603c02b2a66915f4b0))
* log router calls as LiteLLM does ([#29](https://github.com/nonchan7720/meteor-llm/issues/29)) ([e334327](https://github.com/nonchan7720/meteor-llm/commit/e334327c3e4c10765458edf8196cf094888d14e0))
* make the key store safe under concurrent writes and accept Prisma URLs ([#9](https://github.com/nonchan7720/meteor-llm/issues/9)) ([5084711](https://github.com/nonchan7720/meteor-llm/commit/50847119289718072f5bc393d22cd02d4f922e5e))
* match LiteLLM's /key routes and key authentication ([#8](https://github.com/nonchan7720/meteor-llm/issues/8)) ([951a2ed](https://github.com/nonchan7720/meteor-llm/commit/951a2edbf378366c2c441e3f9cca9f5b679f655a))
* send the anthropic-beta headers translated requests need ([#17](https://github.com/nonchan7720/meteor-llm/issues/17)) ([314c8ed](https://github.com/nonchan7720/meteor-llm/commit/314c8ed5f456d9da0bb12c8ff1d5c45553714f0e))


### Code Refactoring

* name the translations' code the Go way ([#22](https://github.com/nonchan7720/meteor-llm/issues/22)) ([0d8fc55](https://github.com/nonchan7720/meteor-llm/commit/0d8fc554f5e917af9f5928a285d9405889d673cb))
* word translation errors in Go instead of Python's exceptions ([#21](https://github.com/nonchan7720/meteor-llm/issues/21)) ([5a9bc75](https://github.com/nonchan7720/meteor-llm/commit/5a9bc75e0a3f106e1de6f235006cc3458b3c26e2))


### Documentation

* include LiteLLM's license in THIRD_PARTY_NOTICES.md ([#48](https://github.com/nonchan7720/meteor-llm/issues/48)) ([aa2ba85](https://github.com/nonchan7720/meteor-llm/commit/aa2ba85f86fc673af0b93f343c133d40a3e8f247))
* split the README into docs/ ([#46](https://github.com/nonchan7720/meteor-llm/issues/46)) ([0aaf438](https://github.com/nonchan7720/meteor-llm/commit/0aaf4383d925f6da5f97fd8983224d08994e3f02))
