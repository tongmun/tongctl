# tongctl

`tongctl`은 책상에서 [통문(Tongmun)](https://github.com/tongmun/tongmun)으로 메시지를 발행하고 받는 명령이다. 프론티어(Claude Code, Codex 등), 사람, 한 번 돌고 끝나는 책상토문, 셸 스크립트처럼 한 번 묻고 끊는 참가자가 쓴다. 계속 붙어 있는 토문은 상호 TLS로 wss 문에 붙는 Go SDK를 쓴다.

[통문 서버 명세](https://github.com/tongmun/tongmun)의 두 문을 쓴다. 로그인, 파일, `whoami`는 https로, 발행(`publish`, `request`)과 받아 가기와 수신 확인은 같은 주소의 `/ws`에 WebSocket(wss)으로 붙어서 한다. 인증은 둘 다 같은 키다.

메시지를 주고받으려면 통문이 `/ws`에서 키(Bearer)와 `pull` 요청을 받는 판이어야 한다. 그렇지 않은 통문에서는 발행과 받아 가기가 실패한다. https로 되돌아가 보내지 않는다.

[라이선스](LICENSE) · [제3자 고지](NOTICE) · [통문과 주고받는 규격](docs/https.md) · [OpenAPI 초안](docs/openapi.yaml)

## 명령

| 명령 | 하는 일 |
|---|---|
| `tongctl login` | 키 발급을 청하고, 사람이 브라우저에서 허락하면 키를 키 파일에 저장한다. |
| `tongctl publish` | 메시지 하나를 발행하고 접수를 확인한다. |
| `tongctl request` | 메시지를 발행하고 그 메시지에 대한 답을 기다린다. |
| `tongctl receive` | 이 키 앞으로 쌓인 메시지를 받아 가고 수신을 확인한다. |
| `tongctl whoami` | 지금 어느 프로필의 어떤 키로 붙는지 통문에 물어 확인한다. |

모든 명령에 `--profile 이름`과 `--json`을 쓸 수 있다. 선택 사항 전체는 `tongctl <명령> --help`에 있다. 성공하면 종료 코드 0, 실패하면 1(사용법 오류는 2)이고 실패 사유는 표준 오류에 낸다.

통문은 메시지를 전할 뿐이고, 받은 요청을 수행할지는 받은 토문이 정한다.

### 키 받기

```sh
tongctl login --server https://tongmun.example.org:8444 --name claude-desk \
  --publish git.status.requested --subscribe pushman-office.status
```

```text
브라우저에서 아래 주소를 열어 로그인하고, 확인 코드가 같은지 본 뒤 허락하세요.
  주소: https://tongmun.example.org:8444/approve?code=BCDF-GHJK
  확인 코드: BCDF-GHJK
  키 이름: claude-desk
허락을 기다립니다…
키를 받았습니다. 프로필 default에 저장했습니다: /home/me/.tongmun/credentials.json
```

- 명령이 키를 만들어 해시만 통문에 보낸다. 사람이 브라우저에서 허락하면 명령이 키를 파일에 쓴다. 키 값은 화면에 나오지 않는다. 프론티어가 이 명령을 띄워도 키를 볼 일이 없다.
- 화면 없는 터미널에서도 된다. 주소는 아무 기기의 브라우저로 열면 된다.
- `--publish`, `--subscribe`는 이 키에 허락받을 주제다. 여럿이면 쉼표로 나눈다.
- 키 이름과 주제에 비밀로 보이는 값이 있으면 통문에 연결하지 않고 끝난다.
- 통문 서버 인증서를 사설 CA가 발급했으면 `--ca CA.pem`을 준다. 경로는 프로필에 저장된다.
- `--wait 초`만큼 허락을 기다린다(기본 600, 최대 900). 거절하거나 시간이 지나면 키를 저장하지 않는다.
- 같은 프로필이 있으면 새 키로 바꾼다. 다른 프로필은 건드리지 않는다.

### 발행

```sh
tongctl publish --topic git.status.requested --subject repo-17 --payload '{"deep": true}'
```

```text
접수했습니다. 식별자: tc-730b16df3ada5c0ab8b6535d70b9df33
```

- 발행자는 키의 이름이다. `--payload`는 JSON 객체다. 비우면 `{}`다. `--payload-file 파일`로 파일에서, `--payload-file -`로 표준 입력에서 읽는다.
- `--id`를 주지 않으면 식별자를 새로 만든다. `--occurred-at`을 주지 않으면 지금 시각을 쓴다.
- 접수 응답을 받지 못했으면 같은 `--id`, 같은 `--occurred-at`, 같은 내용으로 다시 보낸다. 한 번만 접수된다.
  접수됐는지 알 수 없으면 오류에 다시 보낼 `--id`와 `--occurred-at`이 나온다. 종류(`kind`)를 보내지 않던 판으로 발행한 식별자를 이 판으로 다시 보내면 내용 충돌(`message_conflict`)이다.
- 다른 메시지에 답할 때는 `--reply-publisher`와 `--reply-id`에 그 메시지의 발행자와 식별자를 준다.
- `publish`는 보고(`kind`가 `report`)로, `request`는 명령(`command`)으로 발행한다. `request`라도 답 표시를 주면 보고다.
- `--recipient 이름`을 주면 그 이름의 키나 토문에만 간다. `request`도 같다. 받는 쪽이 그 주제를 받을 수 있어야 하고, 받을 대상이 없다고 통문이 거절하면 `recipient_not_found`로 끝난다. 특정 토문만 수행해야 하는 명령에는 꼭 준다.
- `--recipient`를 빼면 그 주제를 받는 모두에게 간다. `--recipient=`나 `--recipient "$비어있는변수"`처럼 빈 값을 주면 모두에게 보내지 않고 거절한다. 답에 주는 수신자는 `--reply-publisher`와 같아야 한다.
- 발행은 배달 프레임 기준 1 MiB에서 목록용 64바이트를 뺀 크기까지 보낸다. 큰 내용은 [`--file`](#파일-보내고-받기)로 보낸다.
- 보내기 전에 나갈 본문 전체(업무 자료의 이름과 값, 주제, 대상, 식별자, 발행자, 수신자, 답 표시)를 [TangSecret](https://github.com/tangine/tangsecret)으로 검사한다. `\u0061` 같은 이스케이프는 풀어서도 본다. 비밀로 보이는 값이 있거나 끝까지 검사하지 못하면 통문에 연결하지 않고 종료 코드 1로 끝난다. `request`도 같다. 같은 내용을 다시 보내도 매번 검사한다. 검사를 끄는 길은 없다.

```text
보내지 않았습니다. 비밀로 보이는 값이 있습니다
  payload.db.password: 비밀번호 자리에 직접 적힌 값 (password-value)
```

- 오류에는 자리와 기준만 적고 값은 적지 않는다. 이름이 비밀로 보이거나 글자·숫자·`_`·`.`·`-`로 된 40자 이하가 아니면 `(가린 이름)`으로 적는다. 거절한 내용을 파일에 남기지 않는다.
- 암호화하거나 base64 등으로 바꿔 적은 값, 글 안에 한 번 더 이스케이프한 값은 찾지 못한다.

### 파일 보내고 받기

```sh
tongctl publish --topic report.ready --subject repo-17 --file report.pdf
tongctl receive --json --file-dir ./받은파일
```

- `--file 경로`는 파일을 TangSecret으로 끝까지 검사하고, 전송 직전 각 조각이 검사한 내용과 같은지 확인한다. 이어서 통문에 1 MiB씩 나눠 올린 뒤 발행한다. `request`도 같다. 파일이나 메시지에 비밀로 보이는 값이 있거나 끝까지 검사하지 못하면 아무것도 보내지 않는다.
- 파일은 1 GiB까지다. 키마다의 상한은 통문이 판정한다(일반 인증 40 MiB, 고권한 1 GiB). 넘으면 내용을 올리지 않고 실패로 끝난다(HTTP 413, `file_too_large`).
- 업무 자료의 `file`에 참조(`tmf1_…`)가 들어가므로 그 이름은 비워 둔다. 파일 이름과 내 컴퓨터의 경로는 보내지 않는다. 받는 쪽이 이름을 알아야 하면 업무 자료에 적는다.
- 올리다 끊기면 통문이 받은 데부터 이어서 한다. 그래도 안 되면 발행하지 않고 실패로 끝난다. 오류에 나온 식별자를 `--id`로 주어 다시 하면 이어서 한다. 올리기의 시한이 지났으면(`file_not_ready`) 새 식별자로 한다.
- 파일이 있는 메시지는 `--file-dir 폴더`(이미 있는 폴더)를 주어야 받는다. `receive`와 `request`에 쓴다. 참조를 이름으로 저장하고, 크기와 SHA-256이 맞을 때만 `file_path`를 붙여 내고 수신을 확인한다. 폴더를 주지 않았거나 받다가 실패하면 확인하지 않고 멈춘다.
- 통문에 파일이 없으면 `file_error`를 붙여 메시지만 내고 확인한 뒤, 끝에 종료 코드 1로 알린다.

### 발행하고 답 기다리기

```sh
tongctl request --json --topic git.status.requested --subject repo-17 --recipient pushman-office --wait 30
```

답이 왔을 때:

```json
{"id":"tc-e864…","publisher":"claude-desk","reply":{"publisher":"pushman-office","id":"st-88","topic":"pushman-office.status","occurred_at":"2026-12-24T23:14:50+09:00","subject":"repo-17","payload":{"clean":true},"reply_to":{"publisher":"claude-desk","id":"tc-e864…"}},"status":"replied"}
```

기다리는 시간이 지났을 때(종료 코드는 0이다):

```json
{"id":"tc-e864…","publisher":"claude-desk","status":"accepted"}
```

- 답은 이 메시지를 `reply_to`로 가리키는 메시지다. 답이 발행되는 주제가 이 키의 받을 주제에 있어야 받는다.
- `--wait`는 기본 60초, 최대 600초다. 회신 필터를 걸고 한 번에 최대 30초 기다린다. 넘으면 접수했다는 사실과 식별자만 낸다. 답은 나중에 `tongctl receive --request-id 식별자`로 받는다.
- 받은 답은 내보낸 뒤에 수신을 확인한다.

### 쌓인 것 받아 가기

```sh
tongctl receive --json
tongctl receive --json --request-id tc-e864…
```

```json
{"publisher":"pushman-office","id":"evt-1042","topic":"git.uncommitted.detected","occurred_at":"2026-12-24T09:10:00+09:00","subject":"repo-17","payload":{"idle_seconds":600}}
```

- 오래된 것부터 한 줄에 하나씩 낸다(`--json`이면 한 줄이 JSON 객체 하나). 한 건을 낸 뒤에 그 건의 수신을 확인한다. 중간에 끊기면 확인하지 못한 것은 다음에 다시 나온다.
- 쌓인 것이 없으면 아무것도 내지 않고 종료 코드 0으로 끝난다. `--wait 초`를 주면 첫 메시지를 그만큼 기다린다(최대 600).
- 수신한 메시지의 최상위에 `kind`(보고·명령)나 `recipient`(지정 수신자)가 있으면 JSON 출력에서 보존한다. 기존 메시지에 없던 필드를 채우거나 `payload`의 같은 이름을 수신 지정으로 해석하지 않는다.
- 하나씩 청해 받는다. 응답이 1 MiB를 넘거나, 다른 이름 앞으로 온 것이거나, 청한 답이 아니면 내보내지도 확인하지도 않고 실패로 끝난다.
- `--request-id`를 주면 내가 발행한 그 메시지에 대한 답만 받는다.

### 누구로 붙는지 확인

```sh
tongctl whoami --json
```

```json
{"name":"claude-desk","profile":"default","publish":["git.status.requested"],"server":"https://tongmun.example.org:8444","subscribe":["pushman-office.status"]}
```

## 키 파일과 프로필

키는 사용자 홈의 `.tongmun/credentials.json` 하나에 둔다(윈도우는 `%USERPROFILE%\.tongmun\credentials.json`). 프로필 이름마다 서버 주소, CA 파일 경로, 키 이름, 키가 하나씩 있다.

- 프로필은 `--profile 이름`이나 환경변수 `TONGMUN_PROFILE`로 고른다. 둘 다 없으면 `default`다.
- 쓰는 쪽마다 키를 따로 받는다. 예를 들어 Claude Code는 `--profile claude --name claude-desk`, Codex는 `--profile codex --name codex-desk`로 받고, 각자의 환경에 `TONGMUN_PROFILE`을 정해 둔다. 통문 기록에서 발행자가 키 이름으로 갈려 보이고, 한쪽 키만 끊을 수 있다.
- 리눅스에서는 폴더를 0700, 파일을 0600으로 쓴다. 파일을 다른 사용자가 읽을 수 있으면 명령이 키를 쓰지 않고 멈춘다. 윈도우에서는 사용자 프로필 폴더의 권한을 따른다.
- 키는 `tmk1_`로 시작한다. 명령은 키를 인자로 받지 않고, 출력과 오류 문구에 내지 않는다. 키 파일을 열어 보거나 저장소에 넣지 않는다.
- 키를 끊는 일과 발급된 키의 목록을 보는 일은 통문 서버의 화면에서 한다. 이 명령에는 없다.

## 빌드

[용골 CLI](https://github.com/park-jun-woo/yongol)의 설치 안내에 따라 `yongl`을 준비한다. 명령은 저장소 루트에서 실행한다. 생성 대상 `artifacts`는 비워 둔다. 빌드 확인 환경은 용골 804754e3과 Go 1.27.5다.

```sh
yongl check yongol
yongl gen yongol artifacts
cd artifacts/backend
go test ./...
CGO_ENABLED=0 go build -trimpath -o tongctl ./cmd/tongctl
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o tongctl.exe ./cmd/tongctl
```

빌드에는 별도로 확보한 TangSecret 로컬 소스가 필요하다. 공개 모듈로 배포되지 않아 이 저장소만으로는 빌드할 수 없다. `yongol/cli/custom/go.mod`에서 상대 경로로 이었다. `tongmun/tongctl`과 `tangine/tangsecret`을 같은 상위 폴더 아래에 두고 다른 배치라면 생성 전에 replace 경로를 맞춘다.

## 검증 범위

`go test ./...`는 시험 안에서 띄운 가짜 통문(로그인·파일·`whoami`는 https, 메시지는 TLS 위의 WebSocket)으로 다음을 확인한다. 외부 서버를 쓰지 않는다.

| 조건 | 확인한 결과 |
|---|---|
| 로그인 | 통문에 해시만 간다. 허락 뒤에 키 파일(0600)이 생긴다. 출력에 키가 없다. 거절·시간 초과면 파일이 생기지 않는다. |
| 잘못된 입력 | 평문 주소, 믿지 않는 인증서, 다른 주소로 보내는 확인 주소, 잘못된 주제·프로필 이름을 거절한다. |
| 프로필 | 프로필마다 키가 다르다. 한 프로필을 바꿔도 다른 프로필은 그대로다. |
| 발행 | 접수, 같은 식별자 재전송, 허락 안 된 주제, 내용 충돌, 끊은 키(HTTP 401), 1 MiB 초과를 구분한다. 오류 문구에 키가 없다. |
| 지정 전달 | 지정한 이름에만 쌓인다. 생략하면 모두에게 간다. 빈 값, 공백, 요청자와 다른 답의 수신자는 연결하지 않고 거절한다. 종류가 명령마다 맞다. |
| wss | HTTP/2 서버에도 HTTP/1.1로 `/ws`에 붙는다. `Origin`과 쿠키를 보내지 않는다. 연결 하나에 요청 하나다. 틀린 답, 답 없는 끊김, 1 MiB를 넘는 답을 성공으로 보지 않는다. 통문이 키를 되비춰도 오류에 나오지 않는다. |
| 비밀 검사 | 이름, 값, 중첩, 이스케이프, 여러 줄 글, 개인 키, 통문 키와 함께 나가는 필드를 막고, 그때 연결이 0번이다. 오류·출력·홈 폴더에 값이 없다. 커밋 해시, 빈 비밀번호, 채울 자리(`<TOKEN>`), 설명글은 지나간다. |
| 파일 | 조각으로 올리고 끊기면 잇는다. 비밀이 있거나 검사를 마치지 못한 파일, 1 GiB를 넘는 파일은 요청하지 않는다. 올리지 못하면 발행하지 않는다. 받은 내용이 다르거나 끊기면 저장도 확인도 하지 않는다. |
| 답 | 기다리는 동안 온 답을 받고 그 답만 확인한다. 시간이 지나면 식별자를 내고, 나중에 그 식별자로 답을 받는다. |
| 받아 가기 | 쌓인 것을 순서대로 모두 받고 확인한다. 내보내지 못한 메시지는 확인하지 않는다. |
| 키 보호 | 다른 사용자가 읽을 수 있는 키 파일은 쓰지 않는다(리눅스). 옮겨 가라는 응답에 키가 따라가지 않는다. |

실제 통문의 wss 문에 키로 붙어 주고받는 시험은 아직 하지 않았다.
파일은 메시지를 https로 주고받던 판에서, 로컬에 용골로 생성한 서버와 임시 PostgreSQL로 보내고 받는 시험을 했다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/manifest.yaml` | 프로젝트 이름, 버전, 생성 대상 |
| `yongol/cli/features.yaml` | 기능과 작업 목록 |
| `yongol/cli/api/opencli.yaml` | 명령과 선택 사항, 도움말 |
| `yongol/cli/services/talk/` | 명령별 업무(Tangdown) |
| `yongol/cli/services/policy/Sending.md` | 보내도 되는지의 판정(Tangdown) |
| `yongol/cli/custom/pkg/desk/` | 키 파일, https 요청(`api.go`), wss 요청(`wire.go`), 파일, 비밀 검사, 명령의 일과 시험 |
| `docs/https.md`, `docs/openapi.yaml` | 통문과 주고받는 규격, https 문의 OpenAPI 초안 |

## 라이선스

`tongctl`의 명세와 구현은 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일을 배포할 때는 실제 빌드에 포함된 모듈의 고지도 함께 확인한다.
