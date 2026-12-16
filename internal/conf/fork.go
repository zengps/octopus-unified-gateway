package conf

// SelfUpdateBlocked, when non-empty, makes the in-panel updater refuse to run and
// return this text instead.
//
// This build carries local unified-gateway features (account-bound egress
// personas, OMP ingress compatibility, channel row list) that no published
// release contains, upstream or fork. The updater swaps the running binary for a
// release download, so it would silently drop those features while keeping the
// same database. Upgrades go through source: merge the new release tag into the
// local unified-gateway branch, rebuild and redeploy (see the fork notes in the
// task README). The latest-release check stays enabled, so the panel still shows
// when a newer upstream version exists.
//
// Kept in its own file so upstream merges never conflict with it.
var SelfUpdateBlocked = "本机二开版包含发布版没有的功能（出口伪装、OMP 兼容等），在线更新会用发布版覆盖并丢失这些功能，已禁用。升级请合并新版本源码后重新构建部署。"
