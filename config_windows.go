package main

import "regexp"

// The built-in channels.yaml points its tunnels at iCloud Drive on a Mac. On
// Windows those become "not here yet" entries, so that a region's file is
// looked for in wireguard\ beside the config (config_save.go, pendingPath).
var macTunnelLine = regexp.MustCompile(`(?m)^([ \t]+)(\w+): ~/Library/[^\r\n]*`)

func init() {
	defaultConfig = macTunnelLine.ReplaceAll(defaultConfig, []byte(`${1}${2}: "### add ${2}.conf here"`))
}
