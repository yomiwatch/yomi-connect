package api

// minServerAPILevel is the lowest API level (X-Yomi-Api-Level, sent by
// yomi-server) that Connect still serves; below it, signed requests get
// 426 server_too_old. A missing header counts as level 1.
//
// The rule for changes: a change that breaks older servers may only ship
// together with raising this minimum, and the minimum may only be raised
// to a level whose last lower server release is at least 12 months old.
// It is a var only so tests can raise it.
var minServerAPILevel = 1
