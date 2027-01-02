# Changelog

## [0.9.0](https://github.com/dac-plane/dac-plane/compare/v0.8.1...v0.9.0) (2027-01-02)


### Features

* **connectors:** add a web search connector ([#257](https://github.com/dac-plane/dac-plane/issues/257)) ([9cb6186](https://github.com/dac-plane/dac-plane/commit/9cb6186c199d05b543740284207844ceda37e45a))
* **connectors:** record what each attempt has been exposed to ([#247](https://github.com/dac-plane/dac-plane/issues/247)) ([0a2f7c7](https://github.com/dac-plane/dac-plane/commit/0a2f7c72b181bb071a91bbef823dd2fd8b96de22))
* **contracts:** let adapters declare closed exposure channels ([#261](https://github.com/dac-plane/dac-plane/issues/261)) ([bf09fa1](https://github.com/dac-plane/dac-plane/commit/bf09fa1783eb0646c26105311b1097672e94fde9))
* **policy:** add exposure rules to tenant policy ([#260](https://github.com/dac-plane/dac-plane/issues/260)) ([dc25a06](https://github.com/dac-plane/dac-plane/commit/dc25a068738468215d2cf0452987571f429d53cd))
* **surface:** let a submitter declare third-party content in a brief ([#262](https://github.com/dac-plane/dac-plane/issues/262)) ([57aa3d4](https://github.com/dac-plane/dac-plane/commit/57aa3d40b6ed64d174847f5882e30340961d50fe))


### Bug Fixes

* **environment:** update vulnerable npm packages in the E2B qualification tools ([#259](https://github.com/dac-plane/dac-plane/issues/259)) ([de5adcb](https://github.com/dac-plane/dac-plane/commit/de5adcbd3cca549852b90578eaab7714e6aa5844))

## [0.8.1](https://github.com/dac-plane/dac-plane/compare/v0.8.0...v0.8.1) (2026-12-28)


### Bug Fixes

* **release:** register the v0.8.1 patch ([0580d12](https://github.com/dac-plane/dac-plane/commit/0580d1237825eddaf430229c6f8658f7326bf0d2))

## [0.8.0](https://github.com/dac-plane/dac-plane/compare/v0.7.0...v0.8.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **codex:** refuse local command execution unless it is allowed ([#233](https://github.com/dac-plane/dac-plane/issues/233))

### Features

* **adr:** seal connector approvals with RFC 3161 timestamps ([#221](https://github.com/dac-plane/dac-plane/issues/221)) ([444011b](https://github.com/dac-plane/dac-plane/commit/444011b93fc4c958357411c769ef618a62d30ea6))
* **deploy:** confine the pilot's runtime adapter to its configured destinations ([#232](https://github.com/dac-plane/dac-plane/issues/232)) ([b39f7ee](https://github.com/dac-plane/dac-plane/commit/b39f7ee5bca8f49f74727d29dd415c4305a4334c)), refs [#220](https://github.com/dac-plane/dac-plane/issues/220)
* **seals:** seal connector approvals with RFC 3161 timestamps (ADR-0035) ([#236](https://github.com/dac-plane/dac-plane/issues/236)) ([e765f11](https://github.com/dac-plane/dac-plane/commit/e765f1197885c17c2b7cb51076479bbe1bd5bf64))


### Bug Fixes

* **agents:** refuse task-scoped connection grants for a suspended agent's tasks ([#231](https://github.com/dac-plane/dac-plane/issues/231)) ([11d1a09](https://github.com/dac-plane/dac-plane/commit/11d1a09ccd3ca402e0540517b02b725f7fd8f1b6))
* **approvals:** approve runtime actions only with a readable proposal ([#228](https://github.com/dac-plane/dac-plane/issues/228)) ([ae52f0e](https://github.com/dac-plane/dac-plane/commit/ae52f0e5486908b9b885063410c466f6d790d11e))
* **codex:** describe or decline every runtime approval ([#222](https://github.com/dac-plane/dac-plane/issues/222)) ([d3fe409](https://github.com/dac-plane/dac-plane/commit/d3fe4093dbbb13f0040dfca342959b78150fe398))
* **codex:** refuse local command execution unless it is allowed ([#233](https://github.com/dac-plane/dac-plane/issues/233)) ([a1afec4](https://github.com/dac-plane/dac-plane/commit/a1afec49a06dc9a7cf001f2a294313525d84682a)), refs [#216](https://github.com/dac-plane/dac-plane/issues/216)
* **codex:** turn off Codex's hosted web search ([#230](https://github.com/dac-plane/dac-plane/issues/230)) ([d81be24](https://github.com/dac-plane/dac-plane/commit/d81be24bc702f75bc24954917c64e00983c0a200)), refs [#215](https://github.com/dac-plane/dac-plane/issues/215)

## [0.7.0](https://github.com/dac-plane/dac-plane/compare/v0.6.0...v0.7.0) (2026-12-04)


### Features

* **a2a:** ([#198](https://github.com/dac-plane/dac-plane/issues/198)) extend the Rust provisioning client lifecycle ([1318ae0](https://github.com/dac-plane/dac-plane/commit/1318ae0a382b92da928a9caa4ab6e8e89c3ee75b))
* **a2a:** confirm and decide runtime action approvals ([#202](https://github.com/dac-plane/dac-plane/issues/202)) ([5c26d53](https://github.com/dac-plane/dac-plane/commit/5c26d53176de77e8533cfcfcbdd7dab0c3d69c4f))
* **a2a:** extend the Rust client with agent suspension and billing ([1318ae0](https://github.com/dac-plane/dac-plane/commit/1318ae0a382b92da928a9caa4ab6e8e89c3ee75b))
* **a2a:** serve delegated work over the Surface API ([#193](https://github.com/dac-plane/dac-plane/issues/193)) ([297d7f7](https://github.com/dac-plane/dac-plane/commit/297d7f7f27fba1d63e94e2794cc8d47904c44a30))
* **attention:** announce requests and serve approval proposals ([#201](https://github.com/dac-plane/dac-plane/issues/201)) ([fb9a9b0](https://github.com/dac-plane/dac-plane/commit/fb9a9b00aa5eb4126bc90c6f37ba688fe1343c5a))


### Bug Fixes

* **adapters:** ([#203](https://github.com/dac-plane/dac-plane/issues/203)) negotiate question text before sending it ([5c59954](https://github.com/dac-plane/dac-plane/commit/5c59954f2a02df0270c628f6832829f059c4bad5))
* **upgrade:** hold failed environment observations until their schema migrates ([#196](https://github.com/dac-plane/dac-plane/issues/196)) ([b3be35d](https://github.com/dac-plane/dac-plane/commit/b3be35d7afd9f9d85dbb3687ce6740134887e008))

## [0.6.0](https://github.com/dac-plane/dac-plane/compare/v0.5.0...v0.6.0) (2026-11-19)


### Features

* **agents:** ([#139](https://github.com/dac-plane/dac-plane/issues/139)) add the agent records and their contracts  ([697fdf2](https://github.com/dac-plane/dac-plane/commit/697fdf208df46ecb10aebb592098e2cef37baad4)), closes [#136](https://github.com/dac-plane/dac-plane/issues/136)
* **agents:** ([#141](https://github.com/dac-plane/dac-plane/issues/141)) store agents and a task's agent reference ([#141](https://github.com/dac-plane/dac-plane/issues/141)) ([4a8485f](https://github.com/dac-plane/dac-plane/commit/4a8485fb1f64f866faa985884df407d3162dabf6)), closes [#136](https://github.com/dac-plane/dac-plane/issues/136)
* **agents:** ([#142](https://github.com/dac-plane/dac-plane/issues/142)) serve agent operations and delegation through the Surface API ([1a74751](https://github.com/dac-plane/dac-plane/commit/1a747518abd545b607cfb5c3a111258c58e04b9d))
* **agents:** ([#143](https://github.com/dac-plane/dac-plane/issues/143)) deliver agent instructions to runtimes that negotiate them  ([2802e12](https://github.com/dac-plane/dac-plane/commit/2802e12cb5d3d7a205cd4474ca351544d25a16d9))
* **api:** ([#84](https://github.com/dac-plane/dac-plane/issues/84)) expose Surface API v1 over the application commands ([0a8f1f9](https://github.com/dac-plane/dac-plane/commit/0a8f1f967105483cc646621c1b714fab19ac8054))
* **api:** ([#90](https://github.com/dac-plane/dac-plane/issues/90)) expose migration administration and authority revocation ([5ac7fa2](https://github.com/dac-plane/dac-plane/commit/5ac7fa22b3e976c162774ef811f36bfcfaf4810f))
* **application:** ([#57](https://github.com/dac-plane/dac-plane/issues/57)) finalize verified artifacts and result reviews ([3a52451](https://github.com/dac-plane/dac-plane/commit/3a5245161e1f43567c50c3f556476f4aaf6762fb))
* **application:** deliver decisions and converge cancellation ([#55](https://github.com/dac-plane/dac-plane/issues/55)) ([7bb523a](https://github.com/dac-plane/dac-plane/commit/7bb523a5aaa3119caf470bd196394e9e0ccd38f6))
* **application:** enforce scoped governed actions ([#56](https://github.com/dac-plane/dac-plane/issues/56)) ([34238eb](https://github.com/dac-plane/dac-plane/commit/34238ebe97032ee72387149dc8e6792bb4895f42))
* **application:** implement authenticated submission and dispatch ([#53](https://github.com/dac-plane/dac-plane/issues/53)) ([955d7be](https://github.com/dac-plane/dac-plane/commit/955d7bea010a0fd23e8b82bc0db26a9de00e8637))
* **application:** ingest provider events and reconcile unknown outcomes ([#54](https://github.com/dac-plane/dac-plane/issues/54)) ([baa31cc](https://github.com/dac-plane/dac-plane/commit/baa31ccb8ffa32b9f48b4184217d13e45025eea0))
* **artifacts:** ([#111](https://github.com/dac-plane/dac-plane/issues/111)) qualify an S3-API artifact store on SeaweedFS ([10d3920](https://github.com/dac-plane/dac-plane/commit/10d392017e65cbfa9c848ce8262212c7cabd1942))
* **artifacts:** ([#158](https://github.com/dac-plane/dac-plane/issues/158)) let a surface read and download a result's artifacts ([9ee8dc8](https://github.com/dac-plane/dac-plane/commit/9ee8dc8709d8cefafc8b64a4be7a7c60aac4980b))
* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) define question and answer text contracts ( ([8d29bf4](https://github.com/dac-plane/dac-plane/commit/8d29bf4885ea0b1c3de389599f870de3a445fa72))
* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) let a person read a question and answer it in words ([#169](https://github.com/dac-plane/dac-plane/issues/169)) ([dae26d7](https://github.com/dac-plane/dac-plane/commit/dae26d7e6e1fbfb0938489f17124c8edeb453caf))
* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) store a question's and an answer's text ([#168](https://github.com/dac-plane/dac-plane/issues/168)) ([44bc6e5](https://github.com/dac-plane/dac-plane/commit/44bc6e5209a1e7fcd37f97cf012e9bccb9bc5e3c))
* **budget:** add budget and spend JSON Schemas with Go agreement tests ([5b8efd0](https://github.com/dac-plane/dac-plane/commit/5b8efd0e2025b0b6c897ea0e90c6516c15fcd5a3))
* **budget:** define authoritative budget accounting and spend authorization ([a2f98b8](https://github.com/dac-plane/dac-plane/commit/a2f98b86c5614f8e98e016ebc8ead7d45ebbd06e))
* **budget:** define reservation, usage, release and spend authorization ([e2a481e](https://github.com/dac-plane/dac-plane/commit/e2a481e3a571a5c0eca63ec44a00c4b1d180754f))
* **connectors:** ([#144](https://github.com/dac-plane/dac-plane/issues/144)) govern external application access ([321cbd9](https://github.com/dac-plane/dac-plane/commit/321cbd9d5e529ef00dcf5b73581aafda70e3a3e4))
* **contracts:** add adapter JSON Schemas with conformance tests ([b0270a4](https://github.com/dac-plane/dac-plane/commit/b0270a4293666e10ec168a1e24586e6390922471))
* **contracts:** add delivery identifiers and exact-bytes digests ([da5796c](https://github.com/dac-plane/dac-plane/commit/da5796c31f342e3d917b0bc4062d71703969f20a))
* **contracts:** define control frames, event streams, binding, hooks and preconditions ([46458a2](https://github.com/dac-plane/dac-plane/commit/46458a2f73071ee2b18edc298e7b6536fb9e168f))
* **contracts:** define versioned provider adapter contracts ([8851ec4](https://github.com/dac-plane/dac-plane/commit/8851ec4aa4f05e2351df6f765eac01fb1d54b8ec))
* **deploy:** ([#117](https://github.com/dac-plane/dac-plane/issues/117)) operate the first dac-plane pilot on v0.1.0 ([22d5e98](https://github.com/dac-plane/dac-plane/commit/22d5e98a0d15214e3b1d157647e2575a6fa33d31))
* **deploy:** ship the deployable control-plane unit ([#86](https://github.com/dac-plane/dac-plane/issues/86)) ([ca20b3e](https://github.com/dac-plane/dac-plane/commit/ca20b3e7438707f58d8735251f8ffb8abc5a7a32))
* **docs:** add "Build an agent product" guide detailing user-facing components and decisions ([5555811](https://github.com/dac-plane/dac-plane/commit/555581196d8f76617c2770b6409a6496858ea3b9))
* **docs:** add decision records section to README.md clarifying dac-plane terminology and architecture ([0a6312b](https://github.com/dac-plane/dac-plane/commit/0a6312bf9c5a19ae5bcbcf60956f0d3985d28442))
* **docs:** refine README.md for clarity on dac-plane functionality and user experience ([1f49f95](https://github.com/dac-plane/dac-plane/commit/1f49f95a70322f9218863402942b5f68660a76d0))
* **docs:** update descriptions in index.md and README.md for clarity on dac-plane functionality ([33f71c1](https://github.com/dac-plane/dac-plane/commit/33f71c16ed28ad62c525b13011a823bb9e0982c5))
* **enforcement:** ([#64](https://github.com/dac-plane/dac-plane/issues/64)) complete M1 hook lifecycle contracts ([034fa93](https://github.com/dac-plane/dac-plane/commit/034fa93e387d4c912a5f2f25eac0b5c8d12651da))
* **environment:** ([#104](https://github.com/dac-plane/dac-plane/issues/104)) qualify E2B Cloud adapter ([00fbf30](https://github.com/dac-plane/dac-plane/commit/00fbf30c234e5c4cc4045c4e0d90092f167ce89c))
* **execution:** add 00002 dispatch migration for fenced retry state ([f65d5f0](https://github.com/dac-plane/dac-plane/commit/f65d5f07945ceec62acb4bfdfcad47daa5031911))
* **execution:** dispatch foundation (migration, store helpers, scheduler) ([64b4d90](https://github.com/dac-plane/dac-plane/commit/64b4d90ad3623280d9ff8c22c5e16c1a082091aa))
* **execution:** dispatch store helpers plus scheduler and exhaustion policy ([1a6c3c3](https://github.com/dac-plane/dac-plane/commit/1a6c3c394d06765ccc52e3e8189521a1090aad55))
* **execution:** selective dispatch claim plus worker-owned lookups ([0e83e92](https://github.com/dac-plane/dac-plane/commit/0e83e926e6197cfcb1dc797cfa94e1f88bbfe5e5))
* **execution:** wire worker into the application composition root ([249e3a4](https://github.com/dac-plane/dac-plane/commit/249e3a4787c3f064311eda2cdab9991a33ae1d7f))
* **execution:** worker dispatch, reconcile and reaper loops ([bba44bd](https://github.com/dac-plane/dac-plane/commit/bba44bd21725e86860c426df712d31e9bc53a1b3))
* **execution:** worker dispatch, reconcile, reaper and loopback port ([2f36c25](https://github.com/dac-plane/dac-plane/commit/2f36c25aa3cad4580788cbdf25ec9d04e11e1d21))
* **identity:** ([#82](https://github.com/dac-plane/dac-plane/issues/82)) authenticate surface actors and map them to principals ([04eece8](https://github.com/dac-plane/dac-plane/commit/04eece8ef01ca690bcf021c0d6fbd2ff42eaa987))
* **identity:** add JSON Schema contracts with Go agreement tests ([ff67622](https://github.com/dac-plane/dac-plane/commit/ff67622a277998d10d61e06fd014cf29aac3cb80))
* **identity:** add typed UUIDv7 record identifiers ([b08de75](https://github.com/dac-plane/dac-plane/commit/b08de750c9e3e3b683cb667fa5b125ec35be4e0a))
* **identity:** define principals and scoped authority decisions ([8b20a4b](https://github.com/dac-plane/dac-plane/commit/8b20a4be894a254bd0917f39bc2d11090fbc5b9b))
* **identity:** define tenant, principal and scoped authority contracts ([17383a1](https://github.com/dac-plane/dac-plane/commit/17383a1531de19906976a34ff5540786046e9474))
* **lifecycle:** ([#61](https://github.com/dac-plane/dac-plane/issues/61)) prove security invariants and restrict migration admin ([76eac80](https://github.com/dac-plane/dac-plane/commit/76eac80d0d82760aa55b5cad6b712d254ff038bf))
* **lifecycle:** add JSON Schema contracts with Go agreement tests ([26df6e2](https://github.com/dac-plane/dac-plane/commit/26df6e214630668febe43f861e29fe5e9c25d6fd))
* **lifecycle:** add support-model identifiers, audit kinds and transition helper ([d46c68e](https://github.com/dac-plane/dac-plane/commit/d46c68eb004ba477e1806ba1a0959239b6141eed))
* **lifecycle:** add support-model JSON Schemas with Go agreement tests ([c3b6fe6](https://github.com/dac-plane/dac-plane/commit/c3b6fe6bd4e6f9fb085a6f13aa66d48f559b7eff))
* **lifecycle:** add task, attention, decision and audit identifiers ([bc190e9](https://github.com/dac-plane/dac-plane/commit/bc190e9d46451c61cbe704dd2a3960be5d4429f1))
* **lifecycle:** define bindings, provider operations, observations, harness and claims ([5f0a24d](https://github.com/dac-plane/dac-plane/commit/5f0a24d63af6463069e2111cf35dadff011716a3))
* **lifecycle:** define lifecycle transitions and audit semantics ([0eb9a30](https://github.com/dac-plane/dac-plane/commit/0eb9a30fb3a48b81169e0619b2e364281b934adc))
* **lifecycle:** define provider support models ([0592279](https://github.com/dac-plane/dac-plane/commit/05922796552d730f57a22417e55344b3cd70c12e))
* **lifecycle:** define task, attempt and attention transitions with audit ([33fde21](https://github.com/dac-plane/dac-plane/commit/33fde21c1c9cd4e67b370d6cefd36dd376e24b28))
* **migration:** ([#62](https://github.com/dac-plane/dac-plane/issues/62)) execute fenced harness transfers ([1d6f99d](https://github.com/dac-plane/dac-plane/commit/1d6f99d7a62a1cf2c709804a549b8d150704cdd1))
* **product-api:** domain model, state machines, approval binding and capability tiers with tests ([ad7bcbf](https://github.com/dac-plane/dac-plane/commit/ad7bcbf5a884ce51eae25268944417477282234e))
* **product-api:** JSON Schemas and OpenAPI 3.1 for events, commands, attention and public API ([ad03e13](https://github.com/dac-plane/dac-plane/commit/ad03e1352baba2c21e55e45fea228438314d7c13))
* **product-tasks:** PostgreSQL schema for milestone 1 with constraint tests ([818bf2f](https://github.com/dac-plane/dac-plane/commit/818bf2fe95226fff12a383f1bde45b5ed9895300))
* **provision:** ([#127](https://github.com/dac-plane/dac-plane/issues/127)) set a tenant's authority policy through trusted provisioning ([2c3019f](https://github.com/dac-plane/dac-plane/commit/2c3019f0f116e7a00af0e3e5e57d4d249fab8b1e))
* **release:** keep the GitHub Release to upgrading and resolved issues ([5f47ab8](https://github.com/dac-plane/dac-plane/commit/5f47ab889dfb5eea5a655e1240798dfdcbcbfcb8))
* **release:** list resolved issues in each GitHub Release ([d36b3ce](https://github.com/dac-plane/dac-plane/commit/d36b3cef82206ce4b27432700709ef210b1e1aeb))
* **release:** publish a final release from its tag ([2ee9a90](https://github.com/dac-plane/dac-plane/commit/2ee9a904d0f256479e3cc0fa4b8eada00ce05d2a))
* **results:** add artifact, revision and review JSON Schemas with agreement tests ([401e41a](https://github.com/dac-plane/dac-plane/commit/401e41ac7e488feea08900fc23ea549840d8531a))
* **results:** define artifacts, result revisions and reviews ([50178bd](https://github.com/dac-plane/dac-plane/commit/50178bd826394deaaed5c2f90b2cfdf0892adc9f))
* **results:** define fenced artifact admission, result revisions and reviews ([28b4029](https://github.com/dac-plane/dac-plane/commit/28b40296371d3c4f8b671df593b0d4e3efd8a33f))
* **runtime:** ([#103](https://github.com/dac-plane/dac-plane/issues/103)) add and qualify the Codex adapter ([2b50d9c](https://github.com/dac-plane/dac-plane/commit/2b50d9c75b9174411bc12415509dba7ca32504a8))
* **runtime:** ([#110](https://github.com/dac-plane/dac-plane/issues/110))  run Codex commands in the assigned environment ([67d078a](https://github.com/dac-plane/dac-plane/commit/67d078a54443907220dd2ff8a8cd7e6c29456c42))
* **simulator:** add artifact, resource, compare and lifecycle scenarios ([#52](https://github.com/dac-plane/dac-plane/issues/52)) ([3b64ea5](https://github.com/dac-plane/dac-plane/commit/3b64ea56fcbea666e2e54a30d8921cc4c4b14086))
* **simulator:** add environment, enforcement and spend simulators ([27533f7](https://github.com/dac-plane/dac-plane/commit/27533f7d2732e10968680744eaf9d1153b337ce8))
* **simulator:** add environment, enforcement and spend simulators ([67ddcbf](https://github.com/dac-plane/dac-plane/commit/67ddcbf878ae5b0395a6392c6fa818e709c338be))
* **simulator:** add scenario core with paced boundaries and effect ledger ([62a0702](https://github.com/dac-plane/dac-plane/commit/62a070270c0ef4b240681e0ab94fa1e742adc611))
* **simulator:** add scripted runtime and stream frames ([c5612f3](https://github.com/dac-plane/dac-plane/commit/c5612f334f37b1792a20e940f46c78c685113d4b))
* **simulator:** add scripted runtime with paced effects and stream frames ([93393ca](https://github.com/dac-plane/dac-plane/commit/93393ca944f0b3b9fcdc0b85b666f759555ba179))
* **storage:** add the authoritative product schema migration ([a18b2f5](https://github.com/dac-plane/dac-plane/commit/a18b2f5c3b8d653a66b4db18cd43a3cf76a7bb9e))
* **storage:** create the PostgreSQL product schema ([823f5a8](https://github.com/dac-plane/dac-plane/commit/823f5a83c062c16988d5b1eee4b3017bd2178db0))
* **storage:** implement transactional lifecycle persistence ([f83574a](https://github.com/dac-plane/dac-plane/commit/f83574a705b5741b2745867c9b472f20484c8fd6))
* **storage:** implement transactional lifecycle persistence ([1ea72a4](https://github.com/dac-plane/dac-plane/commit/1ea72a41c30bcbdf3e6ed26acf4f5b8f4f79aecf))
* **tasks:** ([#100](https://github.com/dac-plane/dac-plane/issues/100)) carry execution briefs to runtime adapters ([1e0c86b](https://github.com/dac-plane/dac-plane/commit/1e0c86b7fd325f25bce603d542b741edf5bed53d))
* **tasks:** ([#106](https://github.com/dac-plane/dac-plane/issues/106)) bind environments to task attempts ([773a448](https://github.com/dac-plane/dac-plane/commit/773a448e1fdda22805285613613307c68d621bb9))
* **tasks:** ([#155](https://github.com/dac-plane/dac-plane/issues/155), [#156](https://github.com/dac-plane/dac-plane/issues/156)) list the tasks a principal can read and the providers it may name ([03123ae](https://github.com/dac-plane/dac-plane/commit/03123ae8f6d21b405b83e5a5a02f10ec08b19c6f))
* **transport:** ([#85](https://github.com/dac-plane/dac-plane/issues/85)) carry ControlFrame over the adapter wire ([fc11489](https://github.com/dac-plane/dac-plane/commit/fc11489fef1be35e030ed9a3fad1497e43b61dfd))


### Bug Fixes

* **adapterkit:** ([#123](https://github.com/dac-plane/dac-plane/issues/123)) keep the session when a stream ends mid-write ([9937943](https://github.com/dac-plane/dac-plane/commit/9937943365484274fed801d85053ce66e30ea7d7))
* **architecture:** close provider contract gaps ([d3b7459](https://github.com/dac-plane/dac-plane/commit/d3b745971f078402a1aea72dbf6858de2862cbd1))
* **architecture:** simplify diagram connectors ([d8f469f](https://github.com/dac-plane/dac-plane/commit/d8f469f48a164e2ade115a1782911c6d4a5833ce))
* **codex:** keep the upload capability out of errors ([a4a2798](https://github.com/dac-plane/dac-plane/commit/a4a279879c606f86dd04336a4f3bfc95d7d8fed2))
* **e2b:** probe exec-server with a WebSocket upgrade ([14b5fcd](https://github.com/dac-plane/dac-plane/commit/14b5fcd52fdb6982e79b24aca10a64ced22a34fa))
* **identity:** align authority with action scope classes and permission lattice ([60548df](https://github.com/dac-plane/dac-plane/commit/60548df358d07bd6a10e9013bc09538a98f88506))
* **lifecycle:** align approvals and task success with the baseline ([400a493](https://github.com/dac-plane/dac-plane/commit/400a4931820ff601cebc2e4edf1e239f2270f777))
* **lifecycle:** bind approvals to the policy generation and provider they were made under ([4c5fa17](https://github.com/dac-plane/dac-plane/commit/4c5fa174204e46047daaeac3ff2935261ead43cb))
* **lifecycle:** reach task success only through review acceptance ([7f1e1e8](https://github.com/dac-plane/dac-plane/commit/7f1e1e8340a21dc3ad8827addf447b1ef0ab771a))
* **recovery:** ([#59](https://github.com/dac-plane/dac-plane/issues/59)) prevent duplicate effects across replay and restart ([77a79f6](https://github.com/dac-plane/dac-plane/commit/77a79f640d0e365e477b15241855936a462768c6))
* **release:** ([#165](https://github.com/dac-plane/dac-plane/issues/165)) read a missing tag from the exit status, not gh's error body ([#177](https://github.com/dac-plane/dac-plane/issues/177)) ([ba88edc](https://github.com/dac-plane/dac-plane/commit/ba88edc0a52f035940c32045b6166f38c0911dba))
* **release:** ([#165](https://github.com/dac-plane/dac-plane/issues/165)) version the adapter kit with the release ([#173](https://github.com/dac-plane/dac-plane/issues/173)) ([73911f4](https://github.com/dac-plane/dac-plane/commit/73911f424547593dd63d480cf970754059b6c47c))
* **release:** clear the first scan findings and notice churn ([700bcb9](https://github.com/dac-plane/dac-plane/commit/700bcb94d94f952b22a03d9de91c85b0f1f80b0c))
* **release:** drop the unneeded package annotation ([ba26c5d](https://github.com/dac-plane/dac-plane/commit/ba26c5df1a4f73871d029cc44fb6661dc15f718f))
* **release:** let the clean room reach the published kit ([87a8023](https://github.com/dac-plane/dac-plane/commit/87a802308436d67e758ac0670958b05107f8a00d))
* **release:** link packages to the repository and keep plugins anonymous ([0cf2e29](https://github.com/dac-plane/dac-plane/commit/0cf2e293385d8a23a6e1691fcafe6f7fdf707a45))
* **release:** neutralize issue titles and stop forcing latest ([e7fceee](https://github.com/dac-plane/dac-plane/commit/e7fceee1e8ad0d265191e21f3a6c2d66cadafa33))
* **simulator:** hold no lock across pause boundaries ([358b233](https://github.com/dac-plane/dac-plane/commit/358b2334568381fc8682514b934ca3ae83766c27))
* **storage:** close review gaps in persistence layer ([fc183ab](https://github.com/dac-plane/dac-plane/commit/fc183abd086e6c318cf22afa4fd9e3b116cc75a0))
* **storage:** close Sonar review gaps ([aef4b29](https://github.com/dac-plane/dac-plane/commit/aef4b29f5feb8b6b3e479e649ce24965f60acc72))
* **storage:** close Sonar review gaps and cut duplication ([5d69835](https://github.com/dac-plane/dac-plane/commit/5d698351124b6c05e9d3dea61644b2c80da731c7))
* **storage:** compare replay timestamps at storage precision ([669c3c0](https://github.com/dac-plane/dac-plane/commit/669c3c0c6c84360db14f1f3ace8e7909d9f040d0))
* **storage:** reclaim lapsed outbox leases and claim person-first ([3a3f7e0](https://github.com/dac-plane/dac-plane/commit/3a3f7e0bd085812d1aa43d62127042ce4103d88e))
* **storage:** set-compare revisions and cut test duplication ([b447ab1](https://github.com/dac-plane/dac-plane/commit/b447ab147316a7be38015e431338fb0cd2244b64))
* **worker:** persist cursor before applying reconciled outcome. Part of [#21](https://github.com/dac-plane/dac-plane/issues/21). ([f37ac47](https://github.com/dac-plane/dac-plane/commit/f37ac47c94cc3a7bf7041a5dbebed4d90f025c5c))
* **worker:** poll lapsed processing rows and promote recorded ops late ([91dcc9e](https://github.com/dac-plane/dac-plane/commit/91dcc9e0e06d5748be73df1982b1c112ba1244e6))

## [0.5.0](https://github.com/dac-plane/dac-plane/compare/v0.4.0...v0.5.0) (2026-11-18)


### Features

* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) define question and answer text contracts ( ([8d29bf4](https://github.com/dac-plane/dac-plane/commit/8d29bf4885ea0b1c3de389599f870de3a445fa72))
* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) let a person read a question and answer it in words ([#169](https://github.com/dac-plane/dac-plane/issues/169)) ([dae26d7](https://github.com/dac-plane/dac-plane/commit/dae26d7e6e1fbfb0938489f17124c8edeb453caf))
* **attention:** ([#157](https://github.com/dac-plane/dac-plane/issues/157)) store a question's and an answer's text ([#168](https://github.com/dac-plane/dac-plane/issues/168)) ([44bc6e5](https://github.com/dac-plane/dac-plane/commit/44bc6e5209a1e7fcd37f97cf012e9bccb9bc5e3c))
* **tasks:** ([#155](https://github.com/dac-plane/dac-plane/issues/155), [#156](https://github.com/dac-plane/dac-plane/issues/156)) list the tasks a principal can read and the providers it may name ([03123ae](https://github.com/dac-plane/dac-plane/commit/03123ae8f6d21b405b83e5a5a02f10ec08b19c6f))


### Bug Fixes

* **release:** ([#165](https://github.com/dac-plane/dac-plane/issues/165)) version the adapter kit with the release ([#173](https://github.com/dac-plane/dac-plane/issues/173)) ([73911f4](https://github.com/dac-plane/dac-plane/commit/73911f424547593dd63d480cf970754059b6c47c))
