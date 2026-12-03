#!/bin/bash
# 观澜完整构建：前端 → 嵌入 → 双架构二进制 → 组装 pkg → fnpack 打 fpk
set -euo pipefail
cd "$(dirname "$0")"

PKG_DIR="pkg/guanlan"
FPK="${PKG_DIR}/guanlan.fpk"
MANIFEST="${PKG_DIR}/manifest"

# 版本唯一来源：pkg/guanlan/manifest（发版只改这里 + CHANGELOG.md）
VERSION="$(sed -n 's/^version[[:space:]]*=[[:space:]]*//p' "${MANIFEST}" | head -n 1 | tr -d '[:space:]')"
[ -n "${VERSION}" ] || { echo "无法从 ${MANIFEST} 读取 version"; exit 1; }
echo "版本：${VERSION}"

# Go 工具链：优先 PATH；本机开发可在环境变量 GUANLAN_GOBIN 指定（路径含中文/私有目录时不进仓库）
if [ -n "${GUANLAN_GOBIN:-}" ] && [ -d "${GUANLAN_GOBIN}" ]; then
  export PATH="${GUANLAN_GOBIN}:$PATH"
fi
command -v go >/dev/null || { echo "缺少 Go 工具链（≥1.23）：请安装或在 GUANLAN_GOBIN 指定 bin 目录"; exit 1; }
command -v fnpack >/dev/null || { echo "缺少 fnpack：请安装（见 DEVELOPMENT.md）"; exit 1; }
export GOPROXY=https://goproxy.cn,direct GOSUMDB=off
export npm_config_registry=https://registry.npmmirror.com

echo "[1/5] 前端构建"
if [ -f web/package-lock.json ]; then
  (cd web && npm ci --no-fund --no-audit && npm run build)
else
  (cd web && npm install --no-fund --no-audit && npm run build)
fi

echo "[2/5] 嵌入静态资源"
rm -rf server/internal/api/dist
cp -r web/dist server/internal/api/dist
touch server/internal/api/dist/.gitkeep

echo "[3/5] 后端检查与编译（arm64 + amd64）"
(cd server && go vet ./... && go test ./...)
(cd server && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.appVersion=${VERSION}" -o ../pkg/guanlan/app/server/guanlan-arm64 ./cmd/guanlan)
(cd server && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.appVersion=${VERSION}" -o ../pkg/guanlan/app/server/guanlan-amd64 ./cmd/guanlan)
chmod 755 pkg/guanlan/app/server/guanlan-arm64 pkg/guanlan/app/server/guanlan-amd64
# 本机直跑用的单架构产物
cp "pkg/guanlan/app/server/guanlan-$(uname -m | sed 's/aarch64/arm64/;s/x86_64/amd64/')" ./guanlan

echo "[4/5] 图标与脚本权限"
if [ ! -f pkg/guanlan/ICON.PNG ]; then
  (cd tools/genicon && go run . ../..)
fi
chmod 755 pkg/guanlan/cmd/*

echo "[5/5] fnpack 打包"
REQUIRED=(
  "${PKG_DIR}/manifest"
  "${PKG_DIR}/config/privilege"
  "${PKG_DIR}/config/resource"
  "${PKG_DIR}/ICON.PNG"
  "${PKG_DIR}/ICON_256.PNG"
  "${PKG_DIR}/app/ui/config"
  "${PKG_DIR}/cmd/main"
  "${PKG_DIR}/wizard/config"
)
missing=0
for f in "${REQUIRED[@]}"; do
  if [ ! -e "${f}" ]; then
    echo "缺少 fnpack 必需项：${f}" >&2
    missing=1
  fi
done
[ "${missing}" -eq 0 ] || exit 1

(cd "${PKG_DIR}" && rm -f guanlan.fpk && fnpack build -d .)
[ -f "${FPK}" ] || { echo "fnpack 未生成 ${FPK}"; exit 1; }

echo "完成：$(pwd)/${FPK}"
echo "大小：$(du -h "${FPK}" | cut -f1)（$(stat -c %s "${FPK}") 字节）"
echo "SHA256：$(sha256sum "${FPK}" | cut -d' ' -f1)"
echo "本机二进制：$(pwd)/guanlan"
