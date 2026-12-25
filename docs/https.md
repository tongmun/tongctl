# 통문과 tongctl이 주고받는 규격 · 초안

[통문 서버 명세](https://github.com/tongmun/tongmun)의 두 문을 쓴다. 로그인, 파일, `whoami`, `commands`는 https로, 메시지는 wss로 주고받는다.

통문 자체 `/v1/` 요청과 응답의 모양은 [openapi.yaml](openapi.yaml)에 있다(OpenAPI 3.1.0, 용골 1.0.2의 `yongl openapi check` 통과). 이 문서는 그 밖의 약속을 적는다.

## 문 둘

| 문 | 쓰는 참가자 | 인증 |
|---|---|---|
| wss `/ws` | 계속 붙어 있는 토문 | 상호 TLS |
| wss `/ws` | `tongctl`의 발행, 받아 가기, 수신 확인 | 키(Bearer) |
| https `/v1/` | `tongctl`의 로그인, 파일, `whoami` | 키(Bearer). 로그인은 키 없이 |
| https `/api/{service}/commands` 및 하위 | 토문별 읽기 명령 | 키(Bearer)와 RoleMan 인가 |

`request`는 승인된 주제로 MsgMan에 메시지를 전달한다. `commands`는 통문이 해당 토문의 읽기 전용 HTTP 요청을 중계한다.

## 토문별 읽기 명령

- 목록은 `GET /api/{service}/commands`다. `CommandSet` 권한과 각 작업 권한을 확인한다. 응답은 `service`와 `commands` 배열로 구성한다. 항목은 최대 32개이며 `operationId`, `path`, `parameters`, `output` 네 필드를 갖는다. 작업 ID와 경로는 각각 중복을 허용하지 않는다.
- 호출은 같은 서비스의 `GET /api/{service}/commands/{name}`에 한정한다. 경로와 작업 ID는 각 토문의 실제 OpenAPI가 기준이다. 실행 시 통문에서 권한을 다시 확인한다. CLI는 명령 목록의 경로에 주소나 쿼리를 직접 넣는 것을 허용하지 않는다.
- `parameters`는 최대 8개 필수 쿼리 이름의 배열이다. `--args`는 4096바이트 이내 JSON 객체이며 값은 영숫자로 시작하고 영숫자와 점·밑줄·더하기·붙임표로 구성한 63자 이내의 식별자다.
- `output`은 필드 1~32개의 이름과 유형을 선언한다. 응답은 필드가 정확히 일치하는 평면 객체다. `string`은 입력값과 같은 규칙에 빈 문자열도 허용하고 `integer`는 부호 있는 64비트 정수, `boolean`은 참거짓이다. `datetime`은 RFC 3339이며 `datetime?`에 한해 null을 허용한다.
- 목록과 실행은 합쳐서 30초 이내에 끝나야 한다. 각각 HTTP 200, `application/json`, 64 KiB 이하만 받는다. 응답을 실행 파일이나 셸 명령으로 사용하지 않는다.

## 주소와 본문

- 외부 기준 주소는 `https://jw.tongmun.com`이며 메시지 연결은 `wss://jw.tongmun.com/ws`를 쓴다. 자체 설치 주소는 `https://이름[:포트]` 형식이다. 평문 http는 없다.
- 파일 내용을 제외한 본문은 UTF-8 JSON 객체 하나다. 요청 본문은 1 MiB(1,048,576바이트)까지고, 넘으면 413이다. 큰 내용은 [파일 작업](#파일)으로 보낸다.
- 응답을 다른 주소로 옮기지 않는다(3xx 없음). `tongctl`은 옮겨 가라는 응답을 따라가지 않는다.

## 키

- 꼴: `tmk1_` + 난수 32바이트의 base64url(채움 문자 없이 43자). 모두 48자다. 접두어 `tmk1_`는 비밀 감지기가 알아보라고 고정했다.
- 키는 쓰는 쪽(책상의 프로필)마다 하나씩 따로 받는다. 키마다 이름, 발행할 수 있는 주제, 받을 수 있는 주제가 있다.
- 키의 이름이 발행자다. 통문 기록에서 키마다 갈려 보인다.
- 통문은 키의 SHA-256(소문자 16진수)만 갖는다. 키 원문은 발급 때도 통문에 가지 않는다.
- 첫 판의 키에는 시한이 없다. 시한을 둘 자리(`expires_at`)는 있다.
- 끊은 키와 만료된 키는 401이다.

```http
Authorization: Bearer tmk1_…
```

## 로그인 절차

키를 받는 절차다. 프론티어가 명령을 띄워도 키를 볼 일이 없다.

| 단계 | 누가 | 하는 일 |
|---|---|---|
| 1 | `tongctl login` | 키를 만든다. 키의 해시, 이름, 청하는 주제를 `POST /v1/login/requests`로 보낸다. |
| 2 | 통문 | 청을 저장하고 `request_id`, 확인 코드 `user_code`, 사람이 열 주소 `verification_url`, 끝나는 시각을 돌려준다. |
| 3 | `tongctl login` | 주소와 확인 코드를 화면에 낸다. `POST /v1/login/poll`로 `interval`초마다 묻는다. |
| 4 | 사람 | 브라우저로 주소를 연다. 구글 로그인과 2단계 인증(TOTP)을 한다. 화면의 확인 코드, 키 이름, 주제를 보고 허락하거나 거절한다. |
| 5 | 통문 | 허락이면 그 해시를 그 이름의 키로 등록한다. 그 뒤의 `poll`에 `approved`로 답한다. |
| 6 | `tongctl login` | `approved`를 받으면 키를 키 파일에 쓴다. `denied`, `expired`면 키를 버린다. |

- 브라우저 화면(4단계)은 통문 서버의 일이고 이 초안의 OpenAPI에 넣지 않았다. 로그인할 수 있는 계정은 통문의 설정이 정한다.
- 화면 없는 터미널에서도 된다. 사람은 아무 기기의 브라우저로 주소를 열면 된다.
- `verification_url`은 이 문과 같은 주소(스킴, 호스트, 포트)여야 한다. 다르면 `tongctl`은 화면에 내지 않고 끝낸다.
- 같은 이름의 키가 이미 있을 때 어떻게 할지(주인이 같으면 새 키로 바꾼다 등)는 서버가 정한다. 이 초안은 정하지 않았다.

## 발행, 받아 가기, 답

`tongctl`은 메시지를 https가 아니라 wss로 주고받는다. OpenAPI 초안의 `/v1/messages`, `/v1/deliveries`, `/v1/deliveries/ack`는 쓰지 않는다. wss가 안 되어도 https로 되돌아가지 않는다.

### 붙기

- 주소는 프로필의 서버 주소에서 스킴만 `wss`로, 경로만 `/ws`로 바꾼 것이다. 이름, 포트, CA 검증은 https와 같다.
- HTTP/1.1로 붙고 `Authorization: Bearer tmk1_…`를 싣는다. `Origin`과 쿠키는 보내지 않고, 옮겨 가라는 응답(3xx)을 따라가지 않는다. 압축과 하위 프로토콜은 청하지 않는다.
- 연결 하나에서 요청 하나를 보내고 답 하나를 받은 뒤 닫는다. 등록(`register`)은 하지 않는다.
- 요청과 답은 글(text) 프레임의 UTF-8 JSON 객체 하나이고 각각 1 MiB까지다. 붙기부터 답까지 60초를 넘기지 않는다.

### 프레임

| 요청 | 답 |
|---|---|
| `{"type":"publish","version":1,"publisher","id","topic","occurred_at","subject","payload","kind"}`, 선택 `recipient`, `reply_to` | `{"type":"accepted","version":1,"publisher","id"}` |
| `{"type":"pull","version":1,"limit":1,"wait":0}`, 선택 `reply_to_id` | `{"type":"pulled","version":1,"deliveries":[…]}` |
| `{"type":"ack","version":1,"publisher","id"}` | `{"type":"acked","version":1,"publisher","id"}` |
| 모두 | 거절이면 `{"type":"error","version":1,"code"}` |

- `publisher`는 승인된 키의 이름이다. 프로필 이름이 아니다. `ack`의 `publisher`는 받은 메시지의 발행자다.
- `kind`는 늘 적는다. `publish`는 `report`, `request`는 `command`다. `reply_to`가 있으면 `report`다.
- `recipient`는 받을 이름 하나다. 생략만 전역을 뜻한다. 빈 값은 보내지 않고 거절하며, `reply_to`가 있으면 그 `publisher`와 같아야 한다.
- MsgMan은 발행을 `delivery`로 바꾼 크기가 1 MiB에서 목록용 64바이트를 뺀 값 이하여야 접수한다.
- **답 표시** `reply_to: {publisher, id}`는 "이 메시지는 저 메시지에 대한 답"이라는 표시다. 통문은 답을 요청자에게만 전달한다. 답을 받으려면 답이 발행되는 주제가 키의 받을 주제에 있어야 한다.
- `pull`은 이 키 앞으로 쌓인, 아직 확인하지 않은 배달 가운데 가장 오래된 하나를 준다. 배달의 모양은 OpenAPI 초안의 `/v1/deliveries`와 같고 `kind`와 `recipient`가 더 있을 수 있다. 없으면 빈 배열이다. `reply_to_id`를 주면 내가 발행한 그 메시지에 대한 답만 준다.
- 키는 발급될 때부터 받을 주제를 구독한 것으로 친다. 붙어 있지 않은 동안의 메시지도 쌓인다. 확인 전에 다시 물으면 같은 배달이 다시 나온다. 받는 쪽은 `publisher`와 `id`로 중복을 가린다.
- `wait`는 0~30초다. MsgMan에서 해당 조건의 메시지가 올 때까지 기다리고 기한이 남으면 새로 연결한다.

### 답의 확인

`tongctl`은 답의 종류와 버전을 확인하고 다음을 견준다. 어긋나면 실패로 끝난다.

- `accepted`, `acked`: `publisher`와 `id`가 보낸 것과 같은지
- `pulled`: 배달이 하나 이하인지, `recipient`가 있으면 내 이름인지, `reply_to_id`를 줬으면 `reply_to`가 내 그 메시지인지

발행을 보낸 뒤 답을 확인하지 못했으면 접수됐는지 알 수 없다. 같은 `id`, `occurred_at`, 내용으로 다시 보내면 한 번만 접수된다.

### 거절

붙기 전의 거절은 HTTP 상태로 온다(끊은 키는 401). 붙은 뒤의 거절은 `error`의 `code`로 온다. `tongctl`은 아는 `code`를 아래 사유로 바꿔 적고, 모르는 `code`와 닫는 사유의 글은 화면에 내지 않는다.

| `code` | `tongctl`이 적는 사유 |
|---|---|
| `인증 안 됨` | `unauthorized` |
| `요청 형식 오류` | `bad_request` |
| `등록 전 요청` | `not_registered` |
| `등록 안 된 발행 주제` | `topic_not_registered` |
| `허용 안 된 발행 주제` | `topic_not_allowed` |
| `답할 요청 없음` | `reply_not_allowed` |
| `발행 내용 충돌` | `message_conflict` |
| `확인할 배달 없음` | `delivery_not_found` |
| `파일 준비 안 됨` | `file_not_ready` |
| `전달 불가` | `recipient_not_found` |

## 파일

이 절의 작업은 [서버의 OpenAPI](https://github.com/tongmun/tongmun/blob/main/yongol/cli/api/openapi.yaml)에 있다. 모두 키가 필요하고, 조각과 내용을 뺀 본문은 JSON이다.

| 작업 | 보내는 것 | 답 |
|---|---|---|
| `POST /v1/files` | `message_id`, `size`, `sha256`(소문자 16진수) | `file`, `status`(`uploading`), `offset`. 이미 끝맺었으면 `status`가 `ready`, 메시지가 접수됐으면 `sent` |
| `PUT /v1/files/content?file=…&offset=…` | 그 자리부터의 내용 1바이트~1 MiB. `application/octet-stream`, `Content-Length` 필수 | `file`, 다음 `offset` |
| `POST /v1/files/complete` | `file` | 성공이면 끝맺었다 |
| `POST /v1/files/download` | `publisher`, `id`, `file` | `size`, `sha256` |
| `POST /v1/files/content` | `publisher`, `id`, `file` | 내용 그대로 |

- 참조 `file`은 `tmf1_` + base64url 43자다. 파일은 `message_id`의 메시지에 묶인다. 발행하는 업무 자료의 `file`에 참조를 적는다. 수신할 때는 `file_id`도 인식한다.
- 끊기면 `POST /v1/files`를 같은 값으로 다시 보내고, 답의 `offset`부터 이어 올린다.
- 크기의 상한은 통문이 키의 권한으로 판정한다(일반 인증 40 MiB, 고권한 1 GiB). `tongctl`은 1 GiB를 넘는 파일만 스스로 막는다.
- 받는 쪽은 수신을 확인하기 전에 받고, 크기와 SHA-256을 견준다.
- `tongctl`은 사유 `file_not_ready`(409), `file_not_found`(404), `file_too_large`(413), `file_quota_exceeded`(429)를 알아본다.

## https의 거절

거절의 본문은 `{"code": "...", "error": "..."}`다. `code`는 기계가 읽는 사유, `error`는 사람이 읽는 설명이다. `tongctl`은 상태와 `code`만 화면에 낸다. `code` 값의 목록은 서버가 만들어질 때 정한다.

| 상태 | 뜻 |
|---|---|
| 400 | 요청의 형식이 맞지 않는다. |
| 401 | 키가 없거나, 끊겼거나, 만료됐다. |
| 403 | 이 키에 허락되지 않은 주제다. |
| 404 | 그런 청이나 배달이 없다. |
| 409 | 같은 식별자로 다른 내용을 이미 발행했다. |
| 413 | 본문이 1 MiB를 넘는다. |
| 429 | 요청이 너무 잦다. |
| 503 | 이 문이나 로그인이 설정되지 않았다. |
