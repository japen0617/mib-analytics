#!/usr/bin/env bash
# ==============================================================================
# SNMP Trap 模擬器 - 多平台單一靜態執行檔打包腳本
# 說明：以 CGO_ENABLED=0 一次編譯五大常見平台執行檔輸出至 dist/ 目錄，
#       方便上傳至 GitHub Releases 供未安裝 Go 的使用者直接下載執行。
# ==============================================================================

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"

cd "${ROOT_DIR}"

if ! command -v go >/dev/null 2>&1; then
  echo "錯誤：找不到 go 指令，請先安裝 Go 工具鏈（>= 1.26.2）。" >&2
  exit 1
fi

if [[ ! -f "mib-oid-viewer.html" ]]; then
  echo "錯誤：找不到 mib-oid-viewer.html，無法內嵌前端網頁。" >&2
  exit 1
fi

echo "正在整理與下載 Go 相依模組..."
go mod download

mkdir -p "${DIST_DIR}"

targets=(
  "darwin arm64 trap-sim-darwin-arm64"
  "darwin amd64 trap-sim-darwin-amd64"
  "linux amd64 trap-sim-linux-amd64"
  "linux arm64 trap-sim-linux-arm64"
  "windows amd64 trap-sim-windows-amd64.exe"
)

for entry in "${targets[@]}"; do
  read -r target_os target_arch out_name <<< "${entry}"
  echo "正在編譯 ${target_os}/${target_arch} -> dist/${out_name} ..."
  CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" go build -o "${DIST_DIR}/${out_name}" ./cmd/trap-sim
done

echo ""
echo "多平台靜態執行檔編譯完成，產出檔案清單："
ls -lh "${DIST_DIR}"
