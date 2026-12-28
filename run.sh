#!/bin/sh
# 下载最新的 proxylap 并运行。后面的参数原样传给它：
#   curl -fsSL https://github.com/LinusChen-yf/proxylap/releases/latest/download/run.sh | sh -s -- -rounds 10
set -eu

fail() {
  echo "出错了：$1" >&2
  exit 1
}

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d ' ' -f 1
}

use_old() {
  [ -x "$old" ] || fail "$1"
  echo "$1，这次用以前下载过的版本" >&2
  exe=$old
}

# 全部写在函数里，脚本没下载完整时什么都不会执行。
main() {
  releases=https://github.com/LinusChen-yf/proxylap/releases/latest/download
  case $(uname -s) in
    Darwin) os=darwin cache=$HOME/Library/Caches/proxylap ;;
    Linux) os=linux cache=${XDG_CACHE_HOME:-$HOME/.cache}/proxylap ;;
    *) fail "暂不支持 $(uname -s)" ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "暂不支持 $(uname -m)" ;;
  esac
  file=proxylap-$os-$arch

  # 和内核放在同一个文件夹，proxylap clean 会一起删掉。文件名带校验值，有新版本时才重新下载。
  # 连不上 GitHub 时用以前下载过的，那时已经核对过校验值。
  old=$(ls -t "$cache"/proxylap-* 2>/dev/null | head -n 1)
  if sums=$(curl -fsSL --connect-timeout 15 --max-time 60 "$releases/checksums.txt"); then
    sum=$(echo "$sums" | awk -v file="$file" '$2 == file { print $1 }')
    [ -n "$sum" ] || fail "最新版本里没有 $file"
    exe=$cache/proxylap-$sum
  else
    use_old "连不上 GitHub"
  fi
  if [ ! -x "$exe" ]; then
    mkdir -p "$cache"
    part=$(mktemp "$cache/.part-XXXXXX")
    trap 'rm -f "$part"' EXIT
    trap 'exit 1' HUP INT TERM
    echo "正在下载 proxylap" >&2
    if curl -fL --connect-timeout 15 --speed-limit 1 --speed-time 30 --progress-bar -o "$part" "$releases/$file"; then
      [ "$(sha256 "$part")" = "$sum" ] || fail "校验值对不上，没有使用这个文件"
      chmod 755 "$part"
      rm -f "$cache"/proxylap-*
      mv "$part" "$exe"
    else
      rm -f "$part"
      use_old "下载失败"
    fi
  fi

  # curl | sh 占用了标准输入，提问时改从输出所在的终端读。
  # 不能用 /dev/tty：macOS 的 kqueue 等不了它，会卡住并吞掉按键。
  if [ ! -t 0 ] && [ -t 1 ]; then exec "$exe" "$@" <&1; fi
  exec "$exe" "$@"
}

main "$@"
