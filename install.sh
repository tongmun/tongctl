#!/bin/sh
# sh가 이 함수 전체를 읽은 뒤에만 맨 아래의 호출이 실행된다.
install_tongctl() (
    set -eu
    umask 077
    fail() {
        printf 'tongctl 설치 중단 · %s\n' "$1" >&2
        exit 1
    }
    case ${HOME:-} in
        /*) ;;
        *) fail '사용자 홈 폴더를 확인하세요.' ;;
    esac
    for tool in uname curl openssl sha256sum awk mkdir mktemp chmod mv; do
        command -v "$tool" >/dev/null 2>&1 || fail "$tool 명령이 필요합니다."
    done
    case "$(uname -s)/$(uname -m)" in
        Linux/x86_64|Linux/amd64) asset=tongctl-linux-amd64 ;;
        *) fail '현재 배포판은 Linux amd64와 해당 WSL만 지원합니다.' ;;
    esac
    bin=$HOME/.local/bin
    dest=$bin/tongctl
    if [ -L "$dest" ] || { [ -e "$dest" ] && [ ! -f "$dest" ]; }; then
        fail '기존 ~/.local/bin/tongctl이 일반 파일이 아닙니다. 직접 확인하세요.'
    fi
    base=https://github.com/tongmun/tongctl/releases/latest/download
    cache=$HOME/.cache/tongctl
    mkdir -p "$cache"
    proof=$(mktemp -d "$cache/verify.XXXXXXXX")
    # 같은 태그 재발행 시 latest 리디렉션이 쿼리를 버린다. 먼저 태그를 고정한다.
    location=$(curl -q -fsS --proto '=https' --connect-timeout 15 --max-time 30 \
        -o /dev/null -w '%{redirect_url}' "$base/SHA256SUMS") || fail '최신 릴리스 확인 실패'
    prefix=https://github.com/tongmun/tongctl/releases/download
    tag=${location#"$prefix"/}
    tag=${tag%/SHA256SUMS}
    case "$tag" in
        ''|*[!v0-9.]*) fail '공식 릴리스 경로를 확인하세요.' ;;
    esac
    [ "$location" = "$prefix/$tag/SHA256SUMS" ] || fail '공식 릴리스 주소가 아닙니다.'
    base=$prefix/$tag
    fetch() {
        curl -q -fsSL --proto '=https' --proto-redir '=https' --max-redirs 5 \
            --connect-timeout 15 --max-time 180 --max-filesize "$3" \
            --output "$2" "$base/$1?install=${proof##*.}" || fail "$1 다운로드에 실패했습니다."
    }
    printf '%s\n' 'GitHub 공식 릴리스 서명을 확인합니다.'
    fetch SHA256SUMS "$proof/SHA256SUMS" 1048576
    fetch SHA256SUMS.sig "$proof/SHA256SUMS.sig" 64
    openssl pkeyutl -verify -pubin -inkey /dev/stdin -rawin \
        -in "$proof/SHA256SUMS" -sigfile "$proof/SHA256SUMS.sig" >/dev/null <<'KEY' || fail '서명을 확인할 수 없습니다. OpenSSL 3 이상과 배포 파일을 확인하세요.'
-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAg4T+VMPAswk1F76+EPqjL3GkkegEE/XfFLz7vsbv5vo=
-----END PUBLIC KEY-----
KEY
    expected=$(LC_ALL=C awk -v name="$asset" '
        $2 == name { count++; if (NF == 2 && length($1) == 64 && $1 ~ /^[0-9a-f]+$/) hash=$1 }
        END { if (count != 1 || hash == "") exit 1; print hash }
    ' "$proof/SHA256SUMS") || fail '서명된 목록에서 설치 파일의 SHA256을 확인할 수 없습니다.'
    printf '%s\n' "$asset 다운로드 및 검증 중..."
    mkdir -p "$bin"
    temp=$(mktemp "$bin/.tongctl.XXXXXXXX")
    fetch "$asset" "$temp" 134217728
    actual=$(sha256sum < "$temp")
    [ "${actual%% *}" = "$expected" ] || fail '설치 파일의 SHA256이 다릅니다. 기존 파일은 유지합니다.'
    chmod 755 "$temp"
    mv -fT "$temp" "$dest"
    printf '설치 완료 · %s\n' "$dest"
    current=$(command -v tongctl 2>/dev/null || :)
    if [ "$current" != "$dest" ]; then
        if [ -n "$current" ]; then
            printf '다른 tongctl이 먼저 실행됩니다 · %s\n' "$current"
        else
            printf '%s\n' '~/.local/bin을 PATH에 추가하세요.'
        fi
        printf '%s\n' '현재 터미널에서 다음 줄을 먼저 실행하세요.' 'export PATH="$HOME/.local/bin:$PATH"'
    fi
    printf '%s\n' '다음 명령으로 통문 설치를 시작하세요.' 'tongctl init'
)
install_tongctl
