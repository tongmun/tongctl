# tongctl

`tongctl`은 책상에서 [통문(Tongmun)](https://github.com/tongmun/tongmun)의 https 문으로 메시지를 발행하고 받는 명령이다. 프론티어(Claude Code, Codex 등), 사람, 한 번 돌고 끝나는 책상토문, 셸 스크립트처럼 한 번 묻고 끊는 참가자가 쓴다. 계속 붙어 있는 토문은 통문의 wss 문과 Go SDK를 쓴다.

**통문 서버에는 아직 https 문이 없다.** 이 판(0.1.0)은 [규격 초안](docs/https.md)대로 만들었고 가짜 서버로만 시험했다. 실제 통문에 붙여 본 적은 없다. 서버가 만들어지면 규격의 원본은 통문 저장소의 README가 된다.

[라이선스](LICENSE) · [제3자 고지](NOTICE) · [https 규격 초안](docs/https.md) · [OpenAPI 초안](docs/openapi.yaml)

## 명령

| 명령 | 하는 일 |
|---|---|
| `tongctl login` | 키 발급을 청하고, 사람이 브라우저에서 허락하면 키를 키 파일에 저장한다. |
| `tongctl publish` | 메시지 하나를 발행하고 접수를 확인한다. |
| `tongctl request` | 메시지를 발행하고 그 메시지에 대한 답을 기다린다. |
| `tongctl receive` | 이 키 앞으로 쌓인 메시지를 받아 가고 수신을 확인한다. |
| `tongctl whoami` | 지금 어느 프로필의 어떤 키로 붙는지 통문에 물어 확인한다. |

모든 명령에 `--profile 이름`과 `--json`을 쓸 수 있다. 선택 사항 전체는 `tongctl <명령> --help`에 있다. 성공하면 종료 코드 0, 실패하면 1(사용법 오류는 2)이고 실패 사유는 표준 오류에 낸다.

발행이 곧 명령이다. 통문은 메시지를 전할 뿐이고, 받은 요청을 수행할지는 받은 토문이 정한다.

### 키 받기

```sh
tongctl login --server https://tongmun.example.org:8443 --name claude-desk \
  --publish git.status.requested --subscribe pushman-office.status
```

```text
브라우저에서 아래 주소를 열어 로그인하고, 확인 코드가 같은지 본 뒤 허락하세요.
  주소: https://tongmun.example.org:8443/approve?code=BCDF-GHJK
  확인 코드: BCDF-GHJK
  키 이름: claude-desk
허락을 기다립니다…
키를 받았습니다. 프로필 default에 저장했습니다: /home/me/.tongmun/credentials.json
```

- 명령이 키를 만들어 해시만 통문에 보낸다. 사람이 브라우저에서 허락하면 명령이 키를 파일에 쓴다. 키 값은 화면에 나오지 않는다. 프론티어가 이 명령을 띄워도 키를 볼 일이 없다.
- 화면 없는 터미널에서도 된다. 주소는 아무 기기의 브라우저로 열면 된다.
- `--publish`, `--subscribe`는 이 키에 허락받을 주제다. 여럿이면 쉼표로 나눈다.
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
- 다른 메시지에 답할 때는 `--reply-publisher`와 `--reply-id`에 그 메시지의 발행자와 식별자를 준다.
- 요청 본문이 1 MiB를 넘으면 보내지 않는다. 큰 내용(파일)을 보내는 길은 없다.

### 발행하고 답 기다리기

```sh
tongctl request --json --topic git.status.requested --subject repo-17 --wait 30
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
- `--wait`는 기본 60초, 최대 600초다. 넘으면 접수했다는 사실과 식별자만 낸다. 답은 나중에 `tongctl receive --request-id 식별자`로 받는다.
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
- `--request-id`를 주면 내가 발행한 그 메시지에 대한 답만 받는다.

### 누구로 붙는지 확인

```sh
tongctl whoami --json
```

```json
{"name":"claude-desk","profile":"default","publish":["git.status.requested"],"server":"https://tongmun.example.org:8443","subscribe":["pushman-office.status"]}
```

## 키 파일과 프로필

키는 사용자 홈의 `.tongmun/credentials.json` 하나에 둔다(윈도우는 `%USERPROFILE%\.tongmun\credentials.json`). 프로필 이름마다 서버 주소, CA 파일 경로, 키 이름, 키가 하나씩 있다.

- 프로필은 `--profile 이름`이나 환경변수 `TONGMUN_PROFILE`로 고른다. 둘 다 없으면 `default`다.
- 쓰는 쪽마다 키를 따로 받는다. 예를 들어 Claude Code는 `--profile claude --name claude-desk`, Codex는 `--profile codex --name codex-desk`로 받고, 각자의 환경에 `TONGMUN_PROFILE`을 정해 둔다. 통문 기록에서 발행자가 키 이름으로 갈려 보이고, 한쪽 키만 끊을 수 있다.
- 리눅스에서는 폴더를 0700, 파일을 0600으로 쓴다. 파일을 다른 사용자가 읽을 수 있으면 명령이 키를 쓰지 않고 멈춘다. 윈도우에서는 사용자 프로필 폴더의 권한을 따른다.
- 키는 `tmk1_`로 시작한다. 명령은 키를 인자로 받지 않고, 출력과 오류 문구에 내지 않는다. 키 파일을 열어 보거나 저장소에 넣지 않는다.
- 키를 끊는 일과 발급된 키의 목록을 보는 일은 통문 서버의 화면에서 한다. 이 명령에는 없다.

## 빌드

[용골 CLI](https://github.com/park-jun-woo/yongol)의 설치 안내에 따라 `yongl`을 준비한다. 명령은 저장소 루트에서 실행한다. 생성 대상 `artifacts`는 비워 둔다. 빌드 확인 환경은 용골 1.0.2와 Go 1.27.4다.

```sh
yongl check yongol
yongl gen yongol artifacts
cd artifacts/backend
go test ./...
CGO_ENABLED=0 go build -trimpath -o tongctl ./cmd/tongctl
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o tongctl.exe ./cmd/tongctl
```

## 검증 범위

`go test ./...`는 시험 안에서 띄운 가짜 https 서버(규격 초안대로 답한다)로 다음을 확인한다. 외부 서버를 쓰지 않는다.

| 조건 | 확인한 결과 |
|---|---|
| 로그인 | 통문에 해시만 간다. 허락 뒤에 키 파일(0600)이 생긴다. 출력에 키가 없다. 거절·시간 초과면 파일이 생기지 않는다. |
| 잘못된 입력 | 평문 주소, 믿지 않는 인증서, 다른 주소로 보내는 확인 주소, 잘못된 주제·프로필 이름을 거절한다. |
| 프로필 | 프로필마다 키가 다르다. 한 프로필을 바꿔도 다른 프로필은 그대로다. |
| 발행 | 접수, 같은 식별자 재전송, 허락 안 된 주제(403), 내용 충돌(409), 끊은 키(401), 1 MiB 초과를 구분한다. 오류 문구에 키가 없다. |
| 답 | 기다리는 동안 온 답을 받고 그 답만 확인한다. 시간이 지나면 식별자를 내고, 나중에 그 식별자로 답을 받는다. |
| 받아 가기 | 쌓인 것을 순서대로 모두 받고 확인한다. 내보내지 못한 메시지는 확인하지 않는다. |
| 키 보호 | 다른 사용자가 읽을 수 있는 키 파일은 쓰지 않는다(리눅스). 옮겨 가라는 응답에 키가 따라가지 않는다. |

리눅스(amd64)와 윈도우(amd64)에서 빌드한 실행 파일을 가짜 서버에 붙여 다섯 명령을 실행해 확인했다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/manifest.yaml` | 프로젝트 이름, 버전, 생성 대상 |
| `yongol/cli/features.yaml` | 기능과 작업 목록 |
| `yongol/cli/api/opencli.yaml` | 명령과 선택 사항, 도움말 |
| `yongol/cli/services/talk/` | 명령별 업무(Tangdown) |
| `yongol/cli/custom/pkg/desk/` | 키 파일, https 요청, 명령의 일과 시험 |
| `docs/https.md`, `docs/openapi.yaml` | 통문 https 문 규격 초안 |

## 라이선스

`tongctl`의 명세와 구현은 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일을 배포할 때는 실제 빌드에 포함된 모듈의 고지도 함께 확인한다.
