# Changelog

## [0.45.2](https://github.com/gocov/gocov/compare/v0.45.1...v0.45.2) (2026-12-25)


### Bug Fixes

* build with Go 1.27.5 for six standard-library advisories ([#353](https://github.com/gocov/gocov/issues/353)) ([a861817](https://github.com/gocov/gocov/commit/a8618172329f8acde58721c6007283d5c2932820))

## [0.45.1](https://github.com/gocov/gocov/compare/v0.45.0...v0.45.1) (2026-12-10)


### Bug Fixes

* **cli:** detect the forge from the remote's host, not anywhere in its URL ([#337](https://github.com/gocov/gocov/issues/337)) ([23faca3](https://github.com/gocov/gocov/commit/23faca3ba822a1d4559bbdf570670c03ac767249))
* **profile:** bound a parser's error, which repeated megabytes of the report it refused ([#348](https://github.com/gocov/gocov/issues/348)) ([61c00e2](https://github.com/gocov/gocov/commit/61c00e2d2b0ec87d680cb330581e6dcaa386e718))
* **profile:** bound the length of a report's file path, which the store answered with a 500 ([#346](https://github.com/gocov/gocov/issues/346)) ([7ce50bb](https://github.com/gocov/gocov/commit/7ce50bb9b899ee24a206358d3a9b5f27711620f0))
* refuse reports the store cannot hold, and fuzz the parsers that read them ([#341](https://github.com/gocov/gocov/issues/341)) ([56f1906](https://github.com/gocov/gocov/commit/56f1906e523d0c0338938b627f53946e9e8a720a))
* **server:** answer request text the store cannot hold as malformed, not as a 500 ([#342](https://github.com/gocov/gocov/issues/342)) ([9ff68d1](https://github.com/gocov/gocov/commit/9ff68d1e91898ef5c42145f0eb2c37d53bd311b9))
* **server:** bound the answer to a refused upload, which repeated megabytes of the request ([#352](https://github.com/gocov/gocov/issues/352)) ([4812372](https://github.com/gocov/gocov/commit/4812372827c295f8b3bd28a9eddff3e18fc995a9))
* **server:** bound the uploads page and a branch's length, which the store answered with a 500 ([#345](https://github.com/gocov/gocov/issues/345)) ([e1858cb](https://github.com/gocov/gocov/commit/e1858cb991cdd97089d4cef2e25956a421a7b281))
* **web:** give the tooltip's focus stop a role and a name ([#340](https://github.com/gocov/gocov/issues/340)) ([bcdc9a1](https://github.com/gocov/gocov/commit/bcdc9a1b6352e3f02eb93d318e4d4883c1838eb4))
* **web:** keep the tooltip on screen, hoverable, and dismissible with Escape ([#344](https://github.com/gocov/gocov/issues/344)) ([b910537](https://github.com/gocov/gocov/commit/b91053791f6748aab9aadd627ba64eacabff6e61))

## [0.45.0](https://github.com/gocov/gocov/compare/v0.44.0...v0.45.0) (2026-12-08)


### Features

* list each branch's slowest tests from uploaded JUnit reports ([#329](https://github.com/gocov/gocov/issues/329)) ([7b2287f](https://github.com/gocov/gocov/commit/7b2287f10bdd2c04703edf7bc6463a4377708962))

## [0.44.0](https://github.com/gocov/gocov/compare/v0.43.0...v0.44.0) (2026-12-04)


### Features

* chart workspace coverage over the last 30 days ([#324](https://github.com/gocov/gocov/issues/324)) ([bf5d972](https://github.com/gocov/gocov/commit/bf5d9725b1bc7a146845ba8614eb8b43623dd909))

## [0.43.0](https://github.com/gocov/gocov/compare/v0.42.0...v0.43.0) (2026-12-04)


### Features

* show how workspace coverage moved over 30 days ([#320](https://github.com/gocov/gocov/issues/320)) ([e176d6f](https://github.com/gocov/gocov/commit/e176d6fc824fb8e9764aa7c5f41f994007ce030d))

## [0.42.0](https://github.com/gocov/gocov/compare/v0.41.0...v0.42.0) (2026-12-01)


### Features

* upload several coverage files as one report ([#311](https://github.com/gocov/gocov/issues/311)) ([0d65480](https://github.com/gocov/gocov/commit/0d6548034c3cc2ff4114429ef3a84b260dc80de0))

## [0.41.0](https://github.com/gocov/gocov/compare/v0.40.0...v0.41.0) (2026-11-30)


### Features

* **cli:** detect CircleCI builds ([#307](https://github.com/gocov/gocov/issues/307)) ([fcc3ce5](https://github.com/gocov/gocov/commit/fcc3ce53c5b13dee3c1cc282574b214c56519da8))

## [0.40.0](https://github.com/gocov/gocov/compare/v0.39.0...v0.40.0) (2026-11-30)


### Features

* **cli:** exit 4 when a secret-less upload under -fail-on-gate does not land ([#305](https://github.com/gocov/gocov/issues/305)) ([210c5b6](https://github.com/gocov/gocov/commit/210c5b6fbb5578b6a27aaee9b88dcebd8008d958))

## [0.39.0](https://github.com/gocov/gocov/compare/v0.38.0...v0.39.0) (2026-11-30)


### Features

* **api:** add gate_failed to the upload response and read it in the CLI ([#301](https://github.com/gocov/gocov/issues/301)) ([0604a21](https://github.com/gocov/gocov/commit/0604a218605ec6f28b7140e2600afcc06bdca94c))

## [0.38.0](https://github.com/gocov/gocov/compare/v0.37.0...v0.38.0) (2026-11-28)


### Features

* **cli:** exit 3, not 1, when -fail-on-gate meets a failed gate ([#299](https://github.com/gocov/gocov/issues/299)) ([1a36d07](https://github.com/gocov/gocov/commit/1a36d077dbc8a3ef21d946f918c1e537ba18fc08))

## [0.37.0](https://github.com/gocov/gocov/compare/v0.36.0...v0.37.0) (2026-11-28)


### Features

* carry a part forward to commits that did not upload it ([#296](https://github.com/gocov/gocov/issues/296)) ([05536a9](https://github.com/gocov/gocov/commit/05536a93f70337183857779323e43bfbe8a3f05f))

## [0.36.0](https://github.com/gocov/gocov/compare/v0.35.0...v0.36.0) (2026-11-25)


### Features

* read a PR's view of a commit through the report API ([#292](https://github.com/gocov/gocov/issues/292)) ([29d8a84](https://github.com/gocov/gocov/commit/29d8a8422baa45642a159b9b730dad5c0a343051))


### Bug Fixes

* keep a default-branch commit on the default branch when another branch uploads it ([#290](https://github.com/gocov/gocov/issues/290)) ([9e3f87c](https://github.com/gocov/gocov/commit/9e3f87c4c95737ae81e0e3017f9cbea7ba39c2f5))

## [0.35.0](https://github.com/gocov/gocov/compare/v0.34.0...v0.35.0) (2026-11-24)


### Features

* **deploy:** serve a certificate of your own with GOCOV_TLS=certs ([#289](https://github.com/gocov/gocov/issues/289)) ([2709a6d](https://github.com/gocov/gocov/commit/2709a6d995a8c073476ac7967fe3077b85baa10b))


### Bug Fixes

* build with Go 1.27.4 for GO-2026-6859 ([#286](https://github.com/gocov/gocov/issues/286)) ([e001992](https://github.com/gocov/gocov/commit/e001992bce102ddbc02124c2a21497b37bdc5a64))

## [0.34.0](https://github.com/gocov/gocov/compare/v0.33.0...v0.34.0) (2026-11-06)


### Features

* accept OpenCover XML coverage reports ([#275](https://github.com/gocov/gocov/issues/275)) ([48a3a89](https://github.com/gocov/gocov/commit/48a3a895f4762f242d6bb430f1523c1f08272200))
* accept Xcode xccov JSON coverage reports ([#276](https://github.com/gocov/gocov/issues/276)) ([42c739a](https://github.com/gocov/gocov/commit/42c739a917b29b4539dc585c00df01ad725d11b2))
* cover Rust, Dart, C/C++, Elixir and Scala, and add .NET and Swift to setup ([#279](https://github.com/gocov/gocov/issues/279)) ([e04202c](https://github.com/gocov/gocov/commit/e04202c4d5e4e0b893701dd029b260ddc37f65c9))


### Performance Improvements

* claim the forge push through a lease, not a lock held across the forge ([#273](https://github.com/gocov/gocov/issues/273)) ([295d800](https://github.com/gocov/gocov/commit/295d80062ba348ea71ce31ba3bf5f508e2de304d))
* decode stored coverage blocks by hand, and skip re-merging a single part ([#277](https://github.com/gocov/gocov/issues/277)) ([1b056f3](https://github.com/gocov/gocov/commit/1b056f352ca42e18780a4017fb26774d5a90dabb))

## [0.33.0](https://github.com/gocov/gocov/compare/v0.32.0...v0.33.0) (2026-11-05)


### Features

* split push_ms into the status-lock wait and each forge surface ([#271](https://github.com/gocov/gocov/issues/271)) ([cd635c0](https://github.com/gocov/gocov/commit/cd635c03ff8eadf181492ddbf00dae87aebec378))

## [0.32.0](https://github.com/gocov/gocov/compare/v0.31.0...v0.32.0) (2026-11-05)


### Features

* log pool stats, upload stage timings and UI request durations ([#270](https://github.com/gocov/gocov/issues/270)) ([c0f413f](https://github.com/gocov/gocov/commit/c0f413f73a8aa6e6db02baf2e5f4f0f448ecfeb7))


### Bug Fixes

* bind Bitbucket OIDC tokens to their workspace, show MCP refusals instead of redirecting ([#267](https://github.com/gocov/gocov/issues/267)) ([b07e8d4](https://github.com/gocov/gocov/commit/b07e8d4f837412ede452a09efcb6d6a457d6fb9a))
* bound pre-auth upload buffering, ignore matching cost and stale public visibility ([#265](https://github.com/gocov/gocov/issues/265)) ([2f0ac13](https://github.com/gocov/gocov/commit/2f0ac135ac98568a1bc60ab78acb6db510ad0b63))
* confirm GitHub App installs not started from gocov, and stop replays spending tokenless attempts ([#269](https://github.com/gocov/gocov/issues/269)) ([6d5a836](https://github.com/gocov/gocov/commit/6d5a83613ffe66be438dc287b4a48f8d7cf244a6))
* keep a rotated upload token and a grant disconnect from being undone by connection upkeep ([#268](https://github.com/gocov/gocov/issues/268)) ([e4a582c](https://github.com/gocov/gocov/commit/e4a582cfc5e60d2affce00fba384b08be344ff2d))

## [0.31.0](https://github.com/gocov/gocov/compare/v0.30.1...v0.31.0) (2026-10-28)


### Features

* sign MCP connectors in, so /mcp reads private repos ([#260](https://github.com/gocov/gocov/issues/260)) ([c51798a](https://github.com/gocov/gocov/commit/c51798a956ec506e2496bc1a47b3f18016713fea))

## [0.30.1](https://github.com/gocov/gocov/compare/v0.30.0...v0.30.1) (2026-10-28)


### Bug Fixes

* let claude.ai's connector reach /mcp ([#258](https://github.com/gocov/gocov/issues/258)) ([cc05556](https://github.com/gocov/gocov/commit/cc05556b9b01e6c890665198ba01c5bae1720c9a))

## [0.30.0](https://github.com/gocov/gocov/compare/v0.29.0...v0.30.0) (2026-10-28)


### Features

* serve public reports to MCP connectors at /mcp ([#256](https://github.com/gocov/gocov/issues/256)) ([8bb65b3](https://github.com/gocov/gocov/commit/8bb65b3d66403355fbd7f7a593ff8e70fa236f08))

## [0.29.0](https://github.com/gocov/gocov/compare/v0.28.0...v0.29.0) (2026-10-28)


### Features

* **cli:** serve a commit's report to MCP clients with gocov mcp ([#255](https://github.com/gocov/gocov/issues/255)) ([a7e37dd](https://github.com/gocov/gocov/commit/a7e37ddb0d20c4bf3cfbba4a20c7bd161a442f74))
* read a private repo's report with its upload credential ([#252](https://github.com/gocov/gocov/issues/252)) ([0194ead](https://github.com/gocov/gocov/commit/0194eadbceaf2ba591f4f1fca386b651a5fffafd))

## [0.28.0](https://github.com/gocov/gocov/compare/v0.27.5...v0.28.0) (2026-10-28)


### Features

* read a commit's report back through the API and gocov report ([#249](https://github.com/gocov/gocov/issues/249)) ([e332818](https://github.com/gocov/gocov/commit/e332818f0be01557e8c16ee83fc670baa9fe7ca7))

## [0.27.5](https://github.com/gocov/gocov/compare/v0.27.4...v0.27.5) (2026-10-28)


### Bug Fixes

* **cli:** retry GitHub's OIDC token request on a transient failure ([#247](https://github.com/gocov/gocov/issues/247)) ([3437bf5](https://github.com/gocov/gocov/commit/3437bf55db78377cef9a56aa6416021ec3701ec6))
* **web:** drop the top bar's sign-in link on the login page ([#243](https://github.com/gocov/gocov/issues/243)) ([4b5ee34](https://github.com/gocov/gocov/commit/4b5ee3484b907f4483cf55e8feeac39c391eeb59))

## [0.27.4](https://github.com/gocov/gocov/compare/v0.27.3...v0.27.4) (2026-10-28)


### Bug Fixes

* **deps:** bump Go to 1.27.3 and golang.org/x/text to v0.41.0 ([#236](https://github.com/gocov/gocov/issues/236)) ([6cde5d7](https://github.com/gocov/gocov/commit/6cde5d71f03be22238a0c178c41ddc16384f7569))
* **web:** count the landing page as a pageview ([#235](https://github.com/gocov/gocov/issues/235)) ([0c57bb4](https://github.com/gocov/gocov/commit/0c57bb41be4bdd3cbcaf291a029ee59c037a7582))

## [0.27.3](https://github.com/gocov/gocov/compare/v0.27.2...v0.27.3) (2026-10-05)


### Bug Fixes

* **web:** drop the newly uncovered column from an upload's files ([#224](https://github.com/gocov/gocov/issues/224)) ([b0ae8c0](https://github.com/gocov/gocov/commit/b0ae8c0a29fc2c8dbd201a6d7f1df44da97e440b))

## [0.27.2](https://github.com/gocov/gocov/compare/v0.27.1...v0.27.2) (2026-10-05)


### Bug Fixes

* hide the settings buttons that lead to a 404 when sign-in is off ([#219](https://github.com/gocov/gocov/issues/219)) ([1e5cc90](https://github.com/gocov/gocov/commit/1e5cc90207dd048f82d560aa3a5c0f2be949b030))
* **web:** drop the newly uncovered column from a branch's files ([#222](https://github.com/gocov/gocov/issues/222)) ([8bc9f18](https://github.com/gocov/gocov/commit/8bc9f1882464c5c26fab4ded1701ef901890b63c))
* **web:** drop the Set a gate link when sign-in is off ([#221](https://github.com/gocov/gocov/issues/221)) ([0eea739](https://github.com/gocov/gocov/commit/0eea7394226c05bd18d5230e5524a2bffe0a076a))

## [0.27.1](https://github.com/gocov/gocov/compare/v0.27.0...v0.27.1) (2026-10-03)


### Bug Fixes

* compare coverage deltas over the same parts, and stop flagging test files ([#216](https://github.com/gocov/gocov/issues/216)) ([6f4d3aa](https://github.com/gocov/gocov/commit/6f4d3aa95753424a76cf28f93a13a79b97f7dbe7))

## [0.27.0](https://github.com/gocov/gocov/compare/v0.26.4...v0.27.0) (2026-09-28)


### Features

* **web:** fold long needs-attention lists into one row per kind ([#208](https://github.com/gocov/gocov/issues/208)) ([613bffb](https://github.com/gocov/gocov/commit/613bffb016ba3b337842b88ca21abd0b15e41ecc))

## [0.26.4](https://github.com/gocov/gocov/compare/v0.26.3...v0.26.4) (2026-09-27)


### Bug Fixes

* date a dashboard row by its newest upload, not its commit's first ([#206](https://github.com/gocov/gocov/issues/206)) ([23de776](https://github.com/gocov/gocov/commit/23de77601fc4f2a3846b5411d5bb2a57ae7bb47a))

## [0.26.3](https://github.com/gocov/gocov/compare/v0.26.2...v0.26.3) (2026-09-26)


### Bug Fixes

* link forge surfaces to the merged report, and never compare against a later baseline ([#203](https://github.com/gocov/gocov/issues/203)) ([f9be02c](https://github.com/gocov/gocov/commit/f9be02cd3bafb8bf94f88a2594a34e28edc636d8))

## [0.26.2](https://github.com/gocov/gocov/compare/v0.26.1...v0.26.2) (2026-09-26)


### Bug Fixes

* bump golang.org/x/text for GO-2026-5970; add gofmt, race, govulncheck, workflow audit and a tested release bump ([#198](https://github.com/gocov/gocov/issues/198)) ([d592060](https://github.com/gocov/gocov/commit/d59206066d528686d48fbf908e2be7b39e4f46cb))

## [0.26.1](https://github.com/gocov/gocov/compare/v0.26.0...v0.26.1) (2026-09-25)


### Bug Fixes

* list every part's files on the repo page, not only the last part's ([819fd33](https://github.com/gocov/gocov/commit/819fd3342e7ecffe20ef3c0ef62c2dedd74c39b0))

## [0.26.0](https://github.com/gocov/gocov/compare/v0.25.0...v0.26.0) (2026-09-25)


### Features

* give clover and simplecov their source extensions and file names ([#163](https://github.com/gocov/gocov/issues/163)) ([7cba000](https://github.com/gocov/gocov/commit/7cba00074f0cfba3eff5333e4d06784dcbc47004))
* rebuild the web UI as a single-page app, with a redesigned onboarding ([#146](https://github.com/gocov/gocov/issues/146)) ([2b770e8](https://github.com/gocov/gocov/commit/2b770e8f951ae72e1f246810b3f8476114967fb7))
* set the web UI in IBM Plex, and keep the design-sync inputs ([#151](https://github.com/gocov/gocov/issues/151)) ([65498c4](https://github.com/gocov/gocov/commit/65498c48f2ceb4e085998d2cc1f27b185088ed11))
* the repo page's upload history pages through its own endpoint ([#176](https://github.com/gocov/gocov/issues/176)) ([2cca661](https://github.com/gocov/gocov/commit/2cca661d2ce656417a99af6b8ebef58598d04c3f))


### Bug Fixes

* a fork PR named like the default branch is not its history ([#167](https://github.com/gocov/gocov/issues/167)) ([2f7950d](https://github.com/gocov/gocov/commit/2f7950db77eb7ae80e0447929eec659b1ccec663))
* bound coverage overlay work by block count, not declared line spans ([#141](https://github.com/gocov/gocov/issues/141)) ([54568fe](https://github.com/gocov/gocov/commit/54568fe3d7a4b076ed17f91a83f69fc29a741adc))
* explain the gate verdict against the baseline the gate judged ([#157](https://github.com/gocov/gocov/issues/157)) ([50385d1](https://github.com/gocov/gocov/commit/50385d1c9eb2abd9f654dbd6405bb779d7636851))
* keep the gate each upload was judged against ([#172](https://github.com/gocov/gocov/issues/172)) ([4de7a46](https://github.com/gocov/gocov/commit/4de7a46d53db7d1c425aab0d0fc92a12a5cb2a9d))
* keep upload and source pages out of search indexes ([#143](https://github.com/gocov/gocov/issues/143)) ([becfb62](https://github.com/gocov/gocov/commit/becfb62a27efe35c8f64a43dda077db7b828940e))
* OIDC uploads need a working forge connection on every forge ([#174](https://github.com/gocov/gocov/issues/174)) ([2b21600](https://github.com/gocov/gocov/commit/2b21600bf15e509bf7aebd29b50670b598e3f22b))
* one line rule for every view of a file's coverage ([#173](https://github.com/gocov/gocov/issues/173)) ([64553e9](https://github.com/gocov/gocov/commit/64553e95f3dc5376bed518d39cfaec3a2237f0ff))
* one rule for PR builds in a branch's history and its baseline ([#178](https://github.com/gocov/gocov/issues/178)) ([ab2099f](https://github.com/gocov/gocov/commit/ab2099f61856e5d6f3dfbac56382de8e9c3b4538))
* record the CI-wiring step again ([#145](https://github.com/gocov/gocov/issues/145)) ([c6db132](https://github.com/gocov/gocov/commit/c6db1329e970c798f2af733fcfeac5f7896caa9e))
* the CLI prints the server's upload warnings ([#179](https://github.com/gocov/gocov/issues/179)) ([2335d85](https://github.com/gocov/gocov/commit/2335d85d1aa7d75a53ee65d04dd0ed3a0e49c0c5))


### Performance Improvements

* latest reports through the lateral read; workspace repos by index ([#177](https://github.com/gocov/gocov/issues/177)) ([7f3cf7f](https://github.com/gocov/gocov/commit/7f3cf7fa633457f389bc69aacbb09b03c54790d0))
* pair diff paths through an index, not a scan per file ([#169](https://github.com/gocov/gocov/issues/169)) ([5779a19](https://github.com/gocov/gocov/commit/5779a1945c71ce093584e018b03845b4087ab48c))
* parallel repo-page reads, cached app shell, leaner settings check ([#175](https://github.com/gocov/gocov/issues/175)) ([0afdb65](https://github.com/gocov/gocov/commit/0afdb65e1d9be9ff0f7eb5d890225ab17e3fdcec))
* push forge surfaces and fetch the PR diff concurrently ([#156](https://github.com/gocov/gocov/issues/156)) ([62c41de](https://github.com/gocov/gocov/commit/62c41de82bee99c55cb23b0cbf10b910f403e3d3))
* read one file, not two whole uploads, for the source view ([#160](https://github.com/gocov/gocov/issues/160)) ([d961334](https://github.com/gocov/gocov/commit/d961334f42f431416ae4a8d61dc7dc4059a6f0d5))
* read only the viewer's repos and all dashboard previews at once ([#164](https://github.com/gocov/gocov/issues/164)) ([6147f2e](https://github.com/gocov/gocov/commit/6147f2e0f63f488d03eca4705baac5f92d38893b))
* read the dashboard's rows in one query, index uploads by repo ([#168](https://github.com/gocov/gocov/issues/168)) ([cae7f6a](https://github.com/gocov/gocov/commit/cae7f6a1478b81e9605777ad2204e1427afe5dad))
* report pages read what they need, side by side ([#180](https://github.com/gocov/gocov/issues/180)) ([88b522b](https://github.com/gocov/gocov/commit/88b522ba49d2dfe9c48d410b48adb157ffbaa530))
* skip file reads for single-part commits, batch them for many ([#159](https://github.com/gocov/gocov/issues/159)) ([829f018](https://github.com/gocov/gocov/commit/829f018f4a56150676b45f2b2d100cb682177bc4))

## [0.25.0](https://github.com/gocov/gocov/compare/v0.24.0...v0.25.0) (2026-09-08)


### ⚠ BREAKING CHANGES

* report, badge and settings URLs changed shape; README badges need the new form. No redirects from the old URLs.

### Features

* scope repo slugs and workspace prefixes per forge ([#137](https://github.com/gocov/gocov/issues/137)) ([55e5cc2](https://github.com/gocov/gocov/commit/55e5cc22e50496ce9ef85cc3daf78a3611181adc))
* the setup wizard leads with OIDC identity tokens instead of the upload token ([#134](https://github.com/gocov/gocov/issues/134)) ([9769d50](https://github.com/gocov/gocov/commit/9769d5081c6bbbe4c534a67c75d7a215ae4c9f55))


### Miscellaneous Chores

* release 0.25.0 ([#138](https://github.com/gocov/gocov/issues/138)) ([732f141](https://github.com/gocov/gocov/commit/732f141828e76b3d3d9fd035c5fef344a5ca2134))

## [0.24.0](https://github.com/gocov/gocov/compare/v0.23.0...v0.24.0) (2026-09-08)


### Features

* GitLab CI/CD Catalog component in the docs, the wizard and the release flow ([#131](https://github.com/gocov/gocov/issues/131)) ([aa0db9e](https://github.com/gocov/gocov/commit/aa0db9e956bc7ed7c263171264d85c2152ea1876))
* onboarding product events for the analytics snippet ([#125](https://github.com/gocov/gocov/issues/125)) ([099b8fc](https://github.com/gocov/gocov/commit/099b8fc16d028febc8233f942bc107bf32edc353))
* self-host on-ramp for the production compose file ([#130](https://github.com/gocov/gocov/issues/130)) ([9ed8579](https://github.com/gocov/gocov/commit/9ed857972dcf58e74c887ef8a33bc99f66b9fca1))


### Bug Fixes

* send click events over sendBeacon before the page navigates ([#127](https://github.com/gocov/gocov/issues/127)) ([cd907bf](https://github.com/gocov/gocov/commit/cd907bfdd0223afe2bffe71bb26b33b09c809a4e))
* stop the memory store aliasing user forge-workspace snapshots ([#128](https://github.com/gocov/gocov/issues/128)) ([d66ec65](https://github.com/gocov/gocov/commit/d66ec658e42cd9d684e75f5615c9d54af6bce8f5))

## [0.23.0](https://github.com/gocov/gocov/compare/v0.22.0...v0.23.0) (2026-09-06)


### Features

* page leaves, web vitals and setup-page session replay in the analytics snippet ([#123](https://github.com/gocov/gocov/issues/123)) ([e7d3a8c](https://github.com/gocov/gocov/commit/e7d3a8c30cd151242a095bc42189943fcfe9be87))

## [0.22.0](https://github.com/gocov/gocov/compare/v0.21.0...v0.22.0) (2026-09-06)


### Features

* opt-in PostHog analytics for the web UI ([#121](https://github.com/gocov/gocov/issues/121)) ([290032f](https://github.com/gocov/gocov/commit/290032f31ddb9153e2c7a6e31da917de407255ad))

## [0.21.0](https://github.com/gocov/gocov/compare/v0.20.0...v0.21.0) (2026-09-04)


### Features

* register repos on their first OIDC upload ([#116](https://github.com/gocov/gocov/issues/116)) ([922aebf](https://github.com/gocov/gocov/commit/922aebf1b40cafa396764205df8581b226a502b1))

## [0.20.0](https://github.com/gocov/gocov/compare/v0.19.0...v0.20.0) (2026-09-04)


### Features

* make workspace settings and tokens owner-only ([#113](https://github.com/gocov/gocov/issues/113)) ([9a68410](https://github.com/gocov/gocov/commit/9a684105ca06b2f513528f6bd04d03e42b63c6b2))

## [0.19.0](https://github.com/gocov/gocov/compare/v0.18.0...v0.19.0) (2026-09-04)


### Features

* record workspace roles from the forge ([#111](https://github.com/gocov/gocov/issues/111)) ([49a53e8](https://github.com/gocov/gocov/commit/49a53e850bd63d71919ec3d520b4767894fecae0))

## [0.18.0](https://github.com/gocov/gocov/compare/v0.17.0...v0.18.0) (2026-09-04)


### Features

* directory tree with filters and search for the files card ([#106](https://github.com/gocov/gocov/issues/106)) ([467aa50](https://github.com/gocov/gocov/commit/467aa503e73ea544b3dd336afc67b4023acd86ac))

## [0.17.0](https://github.com/gocov/gocov/compare/v0.16.0...v0.17.0) (2026-09-03)


### Features

* ignore patterns for files that should not count toward coverage ([#100](https://github.com/gocov/gocov/issues/100)) ([92f94dd](https://github.com/gocov/gocov/commit/92f94dd5db07e9a7e7e636498d6ccda310510faa))


### Miscellaneous Chores

* release 0.17.0 ([#102](https://github.com/gocov/gocov/issues/102)) ([2825caa](https://github.com/gocov/gocov/commit/2825caad1ce00f87441a27ec3c7de3c5568410f1))

## [0.16.0](https://github.com/gocov/gocov/compare/v0.15.0...v0.16.0) (2026-09-02)


### Miscellaneous Chores

* release 0.16.0 ([#95](https://github.com/gocov/gocov/issues/95)) ([4adb2b3](https://github.com/gocov/gocov/commit/4adb2b3d51a59f73a5604b117fc65cdc49e94afd))

## [0.15.0](https://github.com/gocov/gocov/compare/v0.14.0...v0.15.0) (2026-09-01)


### Miscellaneous Chores

* release 0.15.0 ([#91](https://github.com/gocov/gocov/issues/91)) ([9ef6c5a](https://github.com/gocov/gocov/commit/9ef6c5ab8b0140885921cd709372b088248258fd))

## [0.14.0](https://github.com/gocov/gocov/compare/v0.13.2...v0.14.0) (2026-08-29)


### Miscellaneous Chores

* release 0.14.0 ([#84](https://github.com/gocov/gocov/issues/84)) ([defe5bf](https://github.com/gocov/gocov/commit/defe5bf431ffe1eddeb942f1c0a55b456460de0e))

## [0.13.2](https://github.com/gocov/gocov/compare/v0.13.1...v0.13.2) (2026-08-29)


### Miscellaneous Chores

* release 0.13.2 ([#79](https://github.com/gocov/gocov/issues/79)) ([2821c28](https://github.com/gocov/gocov/commit/2821c28faa9efb321d738eaa871647e4f68b4b83))

## [0.13.1](https://github.com/gocov/gocov/compare/v0.13.0...v0.13.1) (2026-08-29)


### Miscellaneous Chores

* release 0.13.1 ([#75](https://github.com/gocov/gocov/issues/75)) ([36a70b4](https://github.com/gocov/gocov/commit/36a70b4f6a25a9ea771b4d5a9722c29517c35c00))
