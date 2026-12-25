# tongctl

`tongctl`은 책상에서 [통문(Tongmun)](https://github.com/tongmun/tongmun)으로 메시지를 발행하고 받는 명령이다. 프론티어(Claude Code, Codex 등), 사람, 한 번 돌고 끝나는 책상토문, 셸 스크립트처럼 한 번 묻고 끊는 참가자가 쓴다. 계속 붙어 있는 토문은 상호 TLS로 wss 문에 붙는 Go SDK를 쓴다.

[통문 서버 명세](https://github.com/tongmun/tongmun)의 두 문을 쓴다. 로그인, 파일, `whoami`는 https로, 발행(`publish`, `request`)과 받아 가기와 수신 확인은 같은 주소의 `/ws`에 WebSocket(wss)으로 붙어서 한다. 인증은 둘 다 같은 키다.

메시지를 주고받으려면 통문이 `/ws`에서 키(Bearer)와 `pull` 요청을 받는 판이어야 한다. 그렇지 않은 통문에서는 발행과 받아 가기가 실패한다. https로 되돌아가 보내지 않는다.

[라이선스](LICENSE) · [제3자 고지](NOTICE) · [통문과 주고받는 규격](docs/https.md) · [OpenAPI 초안](docs/openapi.yaml)

## 명령

| 명령 | 하는 일 |
|---|---|
| `tongctl init` | 현재 클러스터에서 비공개 필수 설치를 검토하고 승인된 자원을 준비한다. [설치 조건](#비공개-초기-설치)을 먼저 확인한다. |
| `tongctl login` | 키 발급을 청하고, 사람이 브라우저에서 허락하면 키를 키 파일에 저장한다. |
| `tongctl publish` | 메시지 하나를 발행하고 접수를 확인한다. |
| `tongctl request` | 메시지를 발행하고 그 메시지에 대한 답을 기다린다. |
| `tongctl receive` | 이 키 앞으로 쌓인 메시지를 받아 가고 수신을 확인한다. |
| `tongctl whoami` | 지금 어느 프로필의 어떤 키로 붙는지 통문에 물어 확인한다. |

`init`을 제외한 명령에 `--profile 이름`과 `--json`을 쓸 수 있다. 선택 사항 전체는 `tongctl <명령> --help`에 있다. 성공하면 종료 코드 0, 실패하면 1(사용법 오류는 2)이고 실패 사유는 표준 오류에 낸다.

통문은 메시지를 전할 뿐이고, 받은 요청을 수행할지는 받은 토문이 정한다.

### 비공개 초기 설치

`tongctl init --bundle ./bundle --admin admin@example.org`은 비공개 설치 명령이다. 설치 명세와 클러스터를 검토하고 터미널에서 직접 승인한다. 인자를 생략하면 대화로 입력한다. 메시지용 프로필과 설치 권한은 별개다. 실제 배포판 이미지와 최초 신뢰 자료가 준비되지 않은 환경은 설치를 마칠 수 없다.

- 현재 kubectl 컨텍스트의 표준 Kubernetes 또는 k3s를 재사용한다. 도구·컨텍스트가 없거나 접속이 안 되면 설치하지 않는다. k3s가 필요하면 먼저 운영자가 설치를 승인하고 직접 준비한다. 호스트 설치 명령, sudo, 외부 다운로드는 실행하지 않는다.
- 공용 PostgreSQL, cert-manager, 최초 신뢰와 관리자 등록 뒤 MsgMan 1개, RoleMan, 통문, TRMan, FrontMan, GateMan, AuditMan 일곱 개를 준비한다. 외부 공개나 선택 토문 설치, 수동 연결은 하지 않는다. 기존 관리자와 인증서, 데이터는 교체하지 않는다. 중단 시 같은 묶음과 같은 관리자로 재실행한다.
- 배포 묶음 루트의 `init.json`은 숫자 `version` 1과 객체 `components`를 가진다. 키는 `postgres`, `cert-manager`, `trust`, `msgman`, `roleman`, `tongmun`, `trman`, `frontman`, `gateman`, `auditman`이다. 각 항목의 `version`은 1.2.3 형태이고, `sha256`은 해당 파일 바이트의 소문자 16진수 64자이며, `images`는 파일에서 사용하는 모든 이미지의 레지스트리 포함 다이제스트 참조 배열이다. 태그는 허용하지 않는다. 루트 지문은 배포 담당자가 별도로 전달한 신뢰 가능한 값과 대조한다.
- 각 `<키>/k8s/init.json`은 미리 검토하고 오프라인에서 렌더링한 Kubernetes JSON이다. 최상위 항목은 `apiVersion: v1`, `kind: List`, `items`뿐이다. 인덱스 64 KiB, 구성별 8 MiB 이내이며 심볼릭 링크·중복 키·리소스 중복·외부 명세·임의 실행 명령을 허용하지 않는다. Secret 원문을 묶음에 넣지 않는다.
- 실제 신뢰 등록과 준비 상태, 인증된 통신, 비공개 GateMan 방어와 AuditMan 실감사 검증이 모두 필요하다. 로그인 화면 응답·리디렉션·401·준비 상태는 관리자가 Google 로그인과 2단계 인증을 마쳤다는 증명이 아니다. 관리자 로그인은 실제 환경에서 별도로 확인한다.

설치에는 Kubernetes 1.30 이상과 NetworkPolicy를 집행하는 CNI, 서버에서 검증한 정규형 명세, 사전 준비된 DB 사용자와 TLS·로그인 설정이 필요하다. 배포 묶음은 독립적으로 출처와 지문을 확인한 것만 사용한다. 묶음의 해시는 파일 손상 여부를 확인하며 배포자 서명을 대신하지 않는다. 이미지와 인증서, 관리 권한, 권한 정책은 적용 전에 검토한다. 설치 화면에서 클러스터 UID를 확인하고 `설치 <루트 SHA256 전체>`를 입력해야 변경이 시작된다.

신뢰 Job과 SQL Job은 최초 등록을 담당한다. 승인된 세 신원은 front·auditman 각 90일, verify-bootstrap 1시간이며 파일 권한은 없다. 재실행으로 만료나 회수가 해제되지 않는다. 이미 실패한 최초 등록 Job은 운영자가 원인과 복구 계획을 검토해야 한다. 확인이 끝난 자원은 재사용하고, 실행마다 새 검증 Job을 만들어 과거 성공을 재사용하지 않는다. 검증용 Job의 보존 정책은 운영자가 관리한다.

**RoleMan 선행 조건**

- `roleman/k8s/init.json`에 전용 Namespace, HTTP 관리용 `roleman-web:8080`, mTLS 인가용 `roleman:8443`, RoleMan Deployment가 필요하다. 기존 묶음은 RoleMan과 이에 맞춘 통문 이미지를 추가하고 인덱스를 다시 생성한다.
- 설치 전 `roleman` 네임스페이스에 전용 PostgreSQL 데이터베이스의 `roleman-db` Secret과 `roleman-tls` Secret을 준비한다. `tongmun` 네임스페이스에는 `tongmun-roleman-tls`가 필요하다. 서버 인증서 DNS는 `roleman.roleman.svc`, 클라이언트 CN과 단일 DNS SAN은 `tongmun`이다. 명령은 Secret 이름만 확인한다. 실제 인증서 검증은 상호 TLS 연결에서 이루어진다.
- `roleman-access` ConfigMap의 `admin-emails`에는 승인한 한 명의 이메일을, `bootstrap-trman`에는 문자열 `true`를 지정한다. RoleMan이 빈 DB에만 최초 권한을 등록한다. 기존 관리자에게 권한이 부족하면 자동 복원하지 않는다.
- `tongmun-roleman-routes` ConfigMap에는 해당 이미지와 같은 용골 판의 `authz.json`을 `frontman.json`, `roleman.json`, `trman.json`, `tongmun.json`으로 제공한다. 통문의 키 신원 확인과 파일 작업도 경로·메서드·작업 이름을 대조한다. 이 확인으로 권한을 부여하지 않는다. 최초 권한은 FrontMan 화면과 홈, RoleMan 화면·조회·저장, TRMan Catalog 조회다. TRMan Change는 포함하지 않는다.
- SQL 등록 후 MsgMan, RoleMan, 통문 순으로 준비를 확인한다. 최초 관리자가 통문 로그인과 2단계 인증을 마친 뒤 FrontMan 홈과 RoleMan 관리 화면·조회, TRMan 카탈로그를 실제로 열어 확인한다. 설정 파일과 TCP 준비 상태는 이 접근을 보증하지 않는다.
- 새 `verify-bootstrap` Job은 AuditMan이 같은 요청 번호로 보낸 `roleman_manage_page_200`과 `roleman_read_state_200`을 모두 확인한다. 두 값 중 하나라도 누락되거나 거짓이면 검증에 실패한다. 인증된 접근을 관측하는 실센서와 최신 AuditMan·검증 Job 이미지를 함께 준비한다.

생성한 명령의 중단·재개와 관리자 보존은 합성 Kubernetes 응답으로 검증했다. RoleMan과 통문은 Kustomize 렌더링 결과에 합성 이미지 참조를 넣어 설치 계획을 확인했다. 공용 PostgreSQL TLS 이미지, 공식 cert-manager 배포판과 실감사 센서는 별도 입력이다. 실제 클러스터 설치와 권한 부여는 확인하지 않았다.

### 키 받기

```sh
tongctl login --server https://jw.tongmun.com --name claude-desk \
  --publish git.status.requested --subscribe pushman-office.status
```

```text
브라우저에서 아래 주소를 열어 로그인하고, 확인 코드가 같은지 본 뒤 허락하세요.
  주소: https://jw.tongmun.com/v1/login?user_code=BCDF-GHJK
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

### PushMan 설정 변경을 위임할 때

아래의 `pushman-office`는 책상에서 상태를 보고하는 예시다. 쿠버 PushMan의 저장소 정책 변경과 구분한다. 정책 변경 명령을 지원하는 배포판에서는 등록된 PushMan 하나를 `request --recipient`로 지정하고, 해당 배포판이 정의한 요청 주제와 회신 주제만 로그인 때 승인받는다. 수신자를 생략하면 구독자 전체에 전달되므로 설정 변경에 사용하지 않는다.

로그인과 주제 승인은 메시지를 주고받는 권한이다. 저장소별 변경 권한은 PushMan이 별도로 확인해야 하며 RoleMan 위임을 확인할 수 없으면 변경을 보류한다. `accepted`는 접수만 의미한다. `replied`여도 지정한 발행자의 응답과 실제 변경 결과를 확인한다. 설정 변경을 GitHub 반출 승인으로 간주하지 않는다.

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
{"name":"claude-desk","profile":"default","publish":["git.status.requested"],"server":"https://jw.tongmun.com","subscribe":["pushman-office.status"]}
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
