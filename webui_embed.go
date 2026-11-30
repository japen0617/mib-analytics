package snmptrapsim

import _ "embed"

// EmbeddedViewerHTML 透過 Go 原生 embed 將離線網頁工具直接打包進單一執行檔。
//
//go:embed mib-oid-viewer.html
var EmbeddedViewerHTML []byte
