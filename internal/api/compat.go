package api

// minServerAPILevel is the lowest API level (X-Yomi-Api-Level, sent by
// yomi-server) that Connect still serves; below it, signed requests get
// 426 server_too_old. A missing header counts as level 1.
//
// The rule for changes: the minimum server API level (this var) may only
// be raised to level L when the newest server release below L is at least
// 12 months old. Announce the raise first in versions.json (connect.planned
// with from) at least 3 months ahead; ship the raised constant only on or
// after from. A change that breaks servers below some level is only
// allowed together with raising the minimum above that level.
// It is a var only so tests can raise it.
var minServerAPILevel = 1
