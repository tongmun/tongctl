# tongctl

```sh
curl -fsSL https://get.tongmun.com | sh
tongctl init
```

Linux amd64와 해당 WSL에서 일반 사용자로 실행한다. 첫 줄은 CLI만 설치하고 둘째 줄은 통문 설치 마법사를 연다. PATH 안내가 나오면 둘째 줄보다 먼저 안내한 명령을 실행한다.

[![통문 설치판 v0.0.1](https://img.shields.io/badge/tongctl-v0.0.1-222222)](https://github.com/tongmun/tongctl/releases/tag/v0.0.1)

`tongctl`은 책상에서 [통문(Tongmun)](https://github.com/tongmun/tongmun)으로 메시지를 발행하고 받는 명령이다. 프론티어(Claude Code, Codex 등), 사람, 한 번 돌고 끝나는 책상토문, 셸 스크립트처럼 한 번 묻고 끊는 참가자가 쓴다. 계속 붙어 있는 토문은 상호 TLS로 wss 문에 붙는 Go SDK를 쓴다.

[통문 서버 명세](https://github.com/tongmun/tongmun)의 두 문을 쓴다. 로그인, 파일, `whoami`, `commands`는 https로, 발행(`publish`, `request`)과 받아 가기와 수신 확인은 같은 주소의 `/ws`에 WebSocket(wss)으로 붙어서 한다. 인증은 둘 다 같은 키다.

메시지를 주고받으려면 통문이 `/ws`에서 키(Bearer)와 `pull` 요청을 받는 판이어야 한다. 그렇지 않은 통문에서는 발행과 받아 가기가 실패한다. https로 되돌아가 보내지 않는다.

[라이선스](LICENSE) · [제3자 고지](NOTICE) · [통문과 주고받는 규격](docs/https.md) · [OpenAPI 초안](docs/openapi.yaml)

## 명령

| 명령 | 하는 일 |
|---|---|
| `tongctl init` | [로컬 또는 고급 설치](#설치와-운영-모드)를 선택해 필수 구성을 준비한다. |
| `tongctl mode [local\|remote]` | 현재 운영 모드를 조회하거나 전환을 요청한다. |
| `tongctl login` | 키 발급을 청하고, 사람이 브라우저에서 허락하면 키를 키 파일에 저장한다. |
| `tongctl publish` | 메시지 하나를 발행하고 접수를 확인한다. |
| `tongctl request` | 메시지를 발행하고 그 메시지에 대한 답을 기다린다. |
| `tongctl receive` | 이 키 앞으로 쌓인 메시지를 받아 가고 수신을 확인한다. |
| `tongctl whoami` | 프로필과 키 이름, 주제, 만료 시각을 조회한다. 서버가 키 분류를 제공하면 `actor_kind`도 표시한다. |
| `tongctl commands` | 토문이 제공하는 읽기 명령 중 지금 허용된 목록을 조회하거나 한 건을 실행한다. |

설치와 운영을 담당하는 `init`·`mode` 외의 명령에 `--profile 이름`과 `--json`을 쓸 수 있다. 선택 사항 전체는 `tongctl <명령> --help`에 있다. 성공하면 종료 코드 0, 실패하면 1(사용법 오류는 2)이고 실패 사유는 표준 오류에 낸다.

통문은 메시지를 전할 뿐이고, 받은 요청을 수행할지는 받은 토문이 정한다.

### 토문의 읽기 명령

먼저 토문 이름으로 목록을 조회한다. 각 토문은 자기 OpenAPI에 작업을 선언한다. 통문은 프로필의 키를 확인하고 RoleMan에서 목록 조회와 각 작업의 실행 권한을 따로 확인한다. 사용할 수 있는 작업의 `operationId`와 필수 입력 `parameters`, 결과 형식 `output`이 JSON으로 나온다.

```sh
tongctl commands --service trman
tongctl commands --service trman --operation ReadStatus --args '{"service":"frontman"}'
```

두 번째 줄은 첫 번째 결과에 `ReadStatus`가 있을 때 쓴다. TRMan의 등록 상태와 AuditMan의 로그 관측 여부는 서로 다른 정보다. 명령이 성공했다는 것은 해당 토문이 명세에 맞게 응답했다는 뜻이다. 실제 서비스 준비 여부는 결과 필드로 확인한다.

- 실행 때도 목록을 새로 조회한다. 인자가 없는 명령은 `--args`를 생략한다. 인자가 있으면 전부 문자열로 적는다. 쿼리로 전송하므로 개인정보와 비밀을 넣지 않는다.
- 같은 토문 아래 허용된 GET 경로만 호출한다. 목록 또는 작업이 거절되거나 30초 안에 정상 응답이 없으면 실패한다. `request`의 메시지 접수 확인과 독립적이다.
- 결과는 항상 JSON으로 출력한다. 누락·추가·중복 필드나 형식 오류, 비밀 검사 실패가 있으면 응답을 출력하지 않는다. 상세 제약은 [읽기 명령 규격](docs/https.md#토문별-읽기-명령)에 있다.

### 설치와 운영 모드

#### Linux amd64 · CLI 설치

[설치 스크립트](install.sh)는 [GitHub 최신 정식 릴리스](https://github.com/tongmun/tongctl/releases/latest)의 `SHA256SUMS.sig`를 내장 Ed25519 공개키로 검증한다. 서명된 목록에서 해당 운영체제와 아키텍처의 실행 파일 지문을 확인하고, 다운로드한 파일의 SHA256과 일치해야 `~/.local/bin/tongctl`을 원자적으로 교체한다. 다운로드나 검증에 실패하면 기존 실행 파일을 유지한다. 설치 파일이 일반 파일이 아닌 경우에도 교체하지 않는다.

- CLI 설치에는 curl, OpenSSL 3 이상, sha256sum, awk 및 Linux 기본 도구가 필요하다. sudo를 호출하거나 셸 설정을 수정하지 않는다. 검증에 사용한 서명과 목록은 `~/.cache/tongctl/`에 보관한다.
- 기존 경로의 tongctl이 먼저 실행되거나 설치 경로가 PATH에 없으면 아래 명령을 실행한다. 전체 경로로 직접 실행할 수도 있다.
- 두 번째 명령인 `tongctl init`은 별도의 시스템 설치 단계다. k3s 설치에는 사용자 동의와 관리자 권한이 필요하다.

```sh
export PATH="$HOME/.local/bin:$PATH"
```

안정화 기간에는 v0.0.1을 다시 발행한다. 태그가 같아도 배포 파일은 달라질 수 있다. 서명은 발행자를, SHA-256은 파일의 일치 여부를 확인한다. 같은 판의 과거 파일과 최신 파일의 발행 순서는 이 두 값만으로 판단할 수 없다.

Linux 또는 systemd가 실행 중인 WSL에서 공식 배포판 `tongctl`을 일반 사용자로 실행한다.

```sh
tongctl init
```

**설치 방식을 먼저 선택한다.** 고급 설치는 AWS 계정과 Route 53 공개 호스팅 영역부터 점검한다. 로컬 또는 고급 3에서 새 PC에 Kubernetes가 없으면 그다음에 k3s 설치 여부를 묻는다. Enter 또는 `y`로 승인한다. `n` 또는 입력 종료 시 중단한다. 관리자 비밀번호는 sudo가 터미널에서 직접 받는다. 승인한 설치는 k3s 서버를 부팅 시 자동 실행하도록 설정한다. 실행 옵션은 `server --disable=traefik --node-name=tongmun`이다. 설치 후 최대 3분간 `tongmun` 노드의 Ready 상태를 기다린 뒤 통문 설치 마법사를 계속한다. 이후 통문 설치를 취소해도 설치된 k3s는 유지된다.

- [공식 스크립트](https://get.k3s.io/)는 [검토한 설치본](https://github.com/k3s-io/k3s/blob/9c065849737a9fb87e82cb63b242531f35c644aa/install.sh)의 SHA256 `458e9226b72420fb539266cb4bed47f1c8f2d0332ce17da5aff4811ba4bd6985`와 대조한다. 값이 달라지면 실행하지 않는다. 이때 최신 tongctl 배포판을 확인한다. k3s 서버 버전은 공식 스크립트의 stable 채널을 따른다.
- 기존 Kubernetes 도구, 접속 설정, 부분 설치 흔적이나 접근 오류가 있으면 k3s를 자동 설치하지 않는다. 기존 설치의 상태와 권한을 확인한다. `--bundle`도 k3s 설치를 제안하지 않는다.
- k3s 설치가 중단되면 자동 재설치하지 않는다. [공식 설치 안내](https://docs.k3s.io/quick-start)에 따라 서비스를 확인하고 `tongctl init`을 다시 실행한다.

**이 PC에서만 쓰려면 로컬 설치를 선택한다.** 처음 설치할 때 설치 방식과 포트 입력에서 각각 Enter를 누르면 로컬 설치와 기본 포트 `18080`을 선택한다. 포트가 이미 사용 중이면 1024부터 65535 사이에서 다른 번호를 입력한다. 설치 완료 후 안내된 주소를 열면 로그인 없이 FrontMan이 보인다. 기본 주소는 `http://localhost:18080/`이다. 로컬 설치에는 Google 계정, 도메인, AWS 계정이 필요 없다. 공식 설치판을 내려받을 때는 인터넷에 연결되어 있어야 한다.

로컬 최초 관리자는 FrontMan에서 RoleMan과 TRMan·MsgMan·GateMan·AuditMan 현황판을 열 수 있다. 설치기는 각 내부 웹 서비스의 TCP 8080 포트와 조회 경로를 대조한다. 고급 설치의 초기 화면 목록에는 로컬 전용 현황판 3종을 추가하지 않는다. `ReadStatus`는 `tongctl` 명령 전용이다. 브라우저에서 `/api/trman/commands/status`로 직접 접근하면 403이 정상이다. TRMan에서 토문 설치나 변경 권한은 자동 부여하지 않는다. 로컬 설치 시 검증한 통문과 필수 토문 7종의 이름·버전을 설치 계획에 따라 `installed.json`으로 전달한다. 이 목록은 설치 시점의 구성이며, 실시간 가동 상태나 TRMan의 설치 후보 목록과 구분한다. 로컬 전용 현황판 3종을 설치할 때 TRMan 카탈로그에 빈 `installed.json`이 없으면 승인 전에 중단한다.

로컬 화면은 같은 컴퓨터의 다른 사용자와 프로그램에서도 열 수 있다. 본인만 쓰는 신뢰할 수 있는 PC에서 사용하고, 공유기·외부 터널·리버스 프록시로 이 포트를 공개하지 않는다. 브라우저에서 로그인을 생략해도 토문 사이의 인증과 RoleMan 권한 검사는 유지한다.

로컬 화면은 설치한 통문 파드에 연결한 동안 열린다. 호스트를 재시작하거나 파드를 교체했다면 `tongctl mode local`을 다시 실행한다.

#### 고급 설치 · AWS

`tongctl init`에서 2번을 선택하면 AWS 구성 메뉴가 열린다. 세 방식 모두 CloudFront와 AWS WAF를 사용하며 비용이 발생한다.

| 번호 | 구성 | 지원 |
|---|---|---|
| 1 | EC2 한 대에 k3s 설치 | 구현 · 유료 통합 검증 전 |
| 2 | EKS와 워커 노드 2개 | 구현 · 유료 통합 검증 전 |
| 3 | 로컬 컴퓨터와 t4g.nano 바스티온 연결 | 아래 절차 사용 |

기존 설치의 `tongctl mode remote`는 3번으로 바로 진입한다.

**고급 1**은 이 PC의 Kubernetes를 사용하지 않는다. AWS CLI v2와 OpenSSH가 필요하다. Route 53 위임·기존 자원과 서명 이미지 검사, 유료 자원 승인을 거쳐 서울의 AL2023 x86_64 t3.large 한 대에 k3s와 원본 서버를 둔다. gp3 48 GiB와 공인 IPv4, VPC·로그·DNS 검증 역할을 포함한다. 최초 부팅 콘솔에서 호스트 키를 고정하고 전용 SSH 키로 관리자 명령을 실행한다. 키는 이 PC의 사용자 설정 폴더 아래 tongctl 전용 폴더에 보관한다. 이 키를 잃으면 자동 재접속할 수 없다. 이미지 가져오기와 비공개 설치 후 EC2 systemd 서비스가 GateMan에 상호 TLS로 연결한다. PC를 종료해도 연결을 유지한다. 단일 인스턴스 장애 시 DB와 제어부도 중단된다.

**고급 2**는 서울 EKS와 두 가용 영역에 걸친 관리형 노드 그룹을 준비한다. t3.large 워커 수는 2대로 고정한다. CloudFront VPC 원본과 GateMan 중계용 t3.small 한 대를 별도로 두며 K3s는 설치하지 않는다. EKS 제어부, EC2 세 대, 공인 IPv4 세 개, 암호화 gp3 루트 볼륨 각 48 GiB, PVC와 로그 등 비용이 추가된다. AWS CLI v2·OpenSSH와 클러스터 버전에 맞는 Linux amd64 kubectl이 필요하다. 설치에 사용한 kubectl은 전용 원본 서버에도 복사한다. 기본 kubeconfig는 변경하지 않는다.

EKS API는 VPC 안과 관리자 IPv4에서 접근한다. 클러스터 생성 주체가 설치 관리자다. 원본 IAM 역할은 GateMan 전용 Secret 조회, 해당 네임스페이스의 포트 포워딩과 대상 확인 권한을 쓴다. 두 워커의 소유·Ready·EC2 호스트 키를 확인한 뒤 이미지 가져오기 전용 SSH 명령으로 서명 이미지를 전달한다. [VPC CNI의 NetworkPolicy](https://docs.aws.amazon.com/eks/latest/userguide/cni-network-policy-configure.html)와 [Pod Identity 기반 EBS CSI 애드온](https://docs.aws.amazon.com/AWSCloudFormation/latest/TemplateReference/aws-resource-eks-addon.html)을 사용한다. [관리형 워커 시작 템플릿](https://docs.aws.amazon.com/eks/latest/userguide/launch-templates.html)의 사용자 데이터에는 공개키만 포함한다. 워커 교체 시에는 동일한 구성으로 다시 실행해 새 노드로 이미지를 가져와야 한다. DB 고가용성을 보장하지 않는다. PVC용 gp3는 Retain이므로 스택 정리 후에도 별도 확인·정리가 필요하다.

**고급 1·2 복구**는 같은 AWS 계정·구성·도메인·관리자와 묶음으로 다시 실행한다. 관리 중인 스택만 재사용하고 기존 k3s를 재설치하지 않는다. 로그인 검증 실패 시 원격 중계와 외부 경로 차단을 시도한다. 스택·디스크를 자동 삭제하지 않으므로 중단 중에도 비용이 든다.

**고급 3에서만 CertMan이 필수다.** 서명된 certman v0.0.1 릴리즈의 release.json·서명·init.json·image.tar가 모두 필요하다. TRMan 초기 명부는 CertMan을 포함한 8종이다. 로컬과 고급 1·2의 7종 구성은 유지한다. CertMan 전용 발급자와 MsgMan mTLS 신원을 준비하고 `certman.status` 발행만 허용한다. 바스티온의 주소와 고정 호스트 키가 확정되면 전용 SSH Secret과 ConfigMap, 원본 IPv4 한 곳의 TCP 22 송신 정책을 적용하고 CertMan 파드를 기동한다.

CertMan은 12시간마다 원본에 갱신 점검을 요청하고 5분마다 다시 확인한다. 원본의 Certbot이 발급 시기를 판단한다. PC를 꺼 둔 동안에도 기존 certbot-renew.timer가 같은 인증서를 관리한다. 전용 강제 명령은 고정된 도메인만 처리하며 일반 셸이나 포트 전달을 허용하지 않는다. nginx가 실제 TLS 연결에서 내놓는 인증서의 체인·도메인·유효 기간과 디스크 지문 일치를 확인한다. 준비 신호가 없으면 외부 연결을 열지 않는다. 인증서가 아직 갱신 시기가 아닐 때는 재발급하지 않는다. 바스티온 원본의 개인 키와 DNS 권한은 파드로 보내지 않는다. CloudFront의 ACM 인증서는 별도다.

**고급 3** 새 설치는 `tongctl init`에서 **2 → 3**을 선택한다. 중간에 `tongctl mode remote`를 따로 실행할 필요가 없다. SSH 도구와 systemd 사용자 세션을 k3s 설치 전에 점검한다. TRMan 초기 명부에는 실제로 선택한 구성요소 버전을 기록하며 로컬 전용 화면 권한은 부여하지 않는다.

GateMan 릴레이 전환은 적용 직전에 배포를 다시 읽는다. Kubernetes가 해당 배포의 동시 수정 충돌을 명시하고 UID와 설정은 그대로이며 버전이 바뀐 경우에만 한 차례 패치를 다시 계산한다. 인증·권한 오류, 일반 요청 거부, 다른 설정 또는 연속 충돌은 즉시 중단한다. 원문 오류에는 환경 정보가 포함될 수 있어 진단에는 오류 종류만 표시한다.

관리자 IP 허용 직후 DNS·원본 연결 지연, HTTP 403 또는 5xx가 발생하면 같은 실행에서 최대 21회 재확인한다. 로그인 전 홈이 공개되어 있으면 즉시 중단한다. Google 로그인과 2단계 인증, FrontMan 홈 확인을 마쳐야 성공으로 표시한다.

`tongctl init`에서 고급 설치를 선택하거나 기존 설치에서 `tongctl mode remote`를 실행한다. 두 경로 모두 같은 마법사로 AWS 준비부터 관리자 로그인과 FrontMan 홈 확인까지 진행한다. 고급 1·2·3 신규 설치는 AWS 사전 점검 후 웹 접속 제한을 묻는다. **Enter는 지역·IP 제한 없음**, `me`는 설치 PC에서 AWS가 확인한 공인 IPv4 하나만, `kr`이나 `US` 등 두 글자 국가코드는 해당 국가만 허용한다. 대소문자를 구분하지 않는다. 몬테네그로는 `country:me`로 선택한다. 잘못된 코드나 공인 IP 확인 실패 시 다시 묻는다. SSH 허용 IP와 웹 범위는 구분해 최종 계획에 표시한다. 새 통문·GateMan·FrontMan·RoleMan 이미지가 포함된 설치판이 필요하다. 구버전은 원격 모드 또는 홈 확인을 지원하지 않을 수 있다.

1. Linux 또는 WSL 사용자 세션에 systemd, OpenSSH 클라이언트와 [AWS CLI v2](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html)를 준비한다. Google 관리자 이메일, 도메인, AWS CLI 프로필(기본 `default`)을 입력한다. 예를 들어 도메인이 `jw.tongmun.com`이면 Google Cloud 콘솔의 웹 애플리케이션 OAuth 클라이언트에 `https://jw.tongmun.com/v1/login`을 등록한다.
2. **선택한 AWS 계정에서 해당 도메인을 관리하는 Route 53 공개 호스팅 영역이 없으면 설치나 모드 변경 전에 멈춘다.** 부모 영역인 `tongmun.com`이 실제로 위임되어 있고 하위 영역으로 따로 위임하지 않았다면 사용할 수 있다. 중복 영역, 잘못된 NS 위임, 조회 권한 부족은 각각 별도로 알려준다. 호스팅 영역을 만들거나 도메인을 구매하지 않는다.
3. 통문 설치 후 현재 공인 IPv4 한 개를 입력한다. 신규 생성·재사용할 스택과 변경할 접근 범위, 원본 인증서 약관, 유지 비용 안내를 검토한다. 이 단계에서 Enter만 누르면 AWS 변경을 취소한다. 승인한 뒤 Google OAuth 클라이언트 JSON의 경로를 지정한다. `redirect_uris` 필드가 아예 없을 때만 Google 콘솔에 등록한 HTTPS 콜백 전체를 직접 입력해 확인한다. 목록이 비었거나 주소가 다르면 설치를 중단한다. JSON 원본은 변경하지 않는다. 기존 불변 인증 설정이 일치하면 재사용한다.
4. 설치기는 [서울 스택](yongol/cli/custom/pkg/desk/remote_stack_regional.json)에 VPC, 서브넷, 라우팅, 보안 그룹, t4g.nano 바스티온·EBS·공인 IPv4, 인증서·VPC Flow Logs용 IAM 역할과 로그 그룹을 준비한다. [미국 동부 스택](yongol/cli/custom/pkg/desk/remote_stack_global.json)에 ACM 인증서, CloudFront VPC 원본과 배포, WAF·IP 집합, Route 53 별칭을 준비한다. 기존 서비스 레코드나 별도 운영 중인 스택을 임의로 인수하지 않는다.
5. CloudFront 비활성·WAF 기본 차단을 확인하고 통문·GateMan 원격 모드를 적용한다. SSH 원본 주소는 입력한 IPv4 하나로 제한하고, 원본 웹 포트는 CloudFront 관리 보안 그룹에만 허용한다. EC2 콘솔 출력으로 확인한 호스트 키를 사용해 전용 SSH 역터널과 GateMan 상호 TLS 연결을 연다. 원본 인증서의 DNS 검증에는 `_acme-challenge` TXT 레코드만 일시 변경하며, 공개 인증서 도메인은 인증서 투명성 로그에 남는다.
6. 설치 PC에서 HTTPS로 비로그인 홈과 API 차단을 확인한 뒤 선택한 웹 범위로 전환한다. 국가 제한에서는 설치 PC도 해당 국가에 있어야 하며, 국가를 판별할 수 없는 요청은 거절한다. `me`에서는 설치 PC와 같은 공인 IP를 사용하는 기기만 접속할 수 있다. 어느 범위에서도 호스트 검증·차단 목록·Google 지정 계정·2단계 인증을 유지한다. 일반 주소 `https://<도메인>/`을 열어 지정 최초 관리자로 로그인한다. 10분 안에 같은 세션에서 FrontMan 루트 화면과 홈 API가 응답해야 한다. 통문은 이번 실행에서 새로 시작한 파드의 성공 기록만 남기며 설치기는 실행 식별자와 시각, 클러스터와 배포 UID, 원격 설정을 대조한다. 재개해도 이전 로그인 기록으로 완료할 수 없다.
7. 재개 시 기존 글로벌 스택의 웹 제한과 `me`의 원래 IPv4를 유지한다. 이전 버전의 한국 전용 스택은 종전 승인 절차를 유지한다. 비대화식 설치와 로컬 설치에는 이 질문이 없다. 동적 차단 목록 동기화는 포함하지 않는다.

**비용 및 권한** · EC2, EBS, 공인 IPv4, WAF, Route 53, CloudWatch 로그에는 유지비가 발생한다. 전송량·요청 수·로그량에 따라 과금이 달라지므로 [AWS 요금 계산기](https://calculator.aws/)로 검토한다. 실패하거나 로컬로 돌아가도 스택은 삭제하지 않아 비용이 계속 발생할 수 있다.

AWS 호출은 지정한 CLI 프로필로 수행한다. 조회 권한이 부족하면 해당 작업에 한정된 관리자 검토용 정책 예시를 표시하며 스스로 권한을 높이지 않는다. 구축 계정에는 위 두 CloudFormation 스택의 생성·조회·변경과 각 템플릿 자원의 프로비저닝 권한이 필요하다. 서울 스택은 이름을 자동 지정하는 IAM 역할을 생성하므로 `CAPABILITY_IAM`을 사용한다. `iam:PassRole`은 전용 인증서·로그 역할과 각각 EC2·VPC Flow Logs 서비스에 한정한다. 설치 전 조직의 권한 경계와 리전 제한을 확인한다.

**중단과 재개** · 고급 3은 같은 관리자·도메인·묶음으로 `tongctl init`을 다시 실행해 원격 설정을 재검증할 수 있다. 비공개 필수 구성이 완료된 이후에는 `tongctl mode remote`로 재개한다. 같은 클러스터·도메인·계정의 소유 표식과 템플릿이 일치하는 완료된 스택만 재사용한다. 스택 변경 중에는 완료를 기다린 뒤 다시 시도한다. 전환 도중 오류가 발생하면 터널 중지와 WAF 차단 및 배포 비활성화를 시도하며, 차단이 확인되지 않으면 로컬 로그인 생략으로 넘어가지 않는다. 파드 교체·재부팅·사용자 세션 종료로 중계가 끊겼다면 같은 명령으로 재연결한다.

설치 승인 후에는 환경 준비부터 서비스 확인까지 다섯 단계로 진행 상황을 표시한다. 자원별 확인 내역은 `tongctl init --verbose`로 볼 수 있다. 실패한 자원과 원인은 기본 화면에도 표시한다.

#### 설치 후 운영 모드

| 명령 | 동작 |
|---|---|
| `tongctl mode` | 현재 운영 모드와 마지막 확인 상태를 조회한다. AWS에 실시간 조회하지 않는다. |
| `tongctl mode local` | 기존 원격 연결과 GateMan을 중지하고 WAF 차단과 CloudFront 비활성화를 확인한 뒤 로컬 화면을 연다. AWS 자원은 유지된다. |
| `tongctl mode remote` | 기존 구성을 점검한 뒤 같은 고급 설치 마법사를 재개한다. |

#### 기존 비공개 설치

웹 화면을 활성화하지 않고 필수 구성만 준비하려면 Gmail 또는 Google Workspace 관리자 이메일을 직접 지정한다.

```sh
tongctl init admin@example.org
```

1. 설치 대상이 하나면 자동으로 선택한다. 두 대상이 있거나 구분이 어려울 때만 `1`(로컬 k3s) 또는 `2`(현재 컨텍스트)로 고른다. Enter는 다시 묻고 `q`는 취소한다. 기존 접속 설정이 있는데 도구가 없으면 중단한다. 기존 클러스터의 접속이 실패하면 재설치하기 전에 권한과 서버 상태를 확인한다.
2. Linux의 `로컬 k3s`는 `/usr/local/bin/k3s kubectl`과 `/etc/rancher/k3s/k3s.yaml`만 사용한다. 기존 kubeconfig나 사용자 환경의 접속 설정을 사용하지 않고 관리자 파일을 복사하지 않는다. 읽기 권한이 없으면 설치 묶음 검증 후 `sudo -v`로 인증하고 고정된 k3s의 kubectl과 승인한 이미지 가져오기만 `sudo -n`으로 실행한다. 비밀번호는 sudo가 터미널에서 직접 받는다. tongctl은 일반 사용자로 실행한다.
3. `현재 컨텍스트`는 기존 kubectl 설정의 표준 Kubernetes 또는 k3s를 사용한다. 기본 설정에서는 설치할 노드에 이미지를 먼저 준비한다. 로컬 Docker 컨테이너 안의 단일 k3s에 자동으로 가져오려면 아래 옵션을 사용한다.
   - Linux에서 `tongctl init --k3s-container cluster:1000`을 실행하면 현재 kubectl 컨텍스트를 선택한다. `cluster`는 실행 중인 Docker 컨테이너 이름이고 `1000`은 컨테이너 안에서 k3s를 실행하는 사용자 UID다. root로 실행하는 경우 `cluster:0`을 쓴다. 고급 1·2 및 오프라인 묶음에는 사용할 수 없다.
   - 현재 컨텍스트로 클러스터와 포트 포워딩에 접근할 수 있고 로컬 Docker 소켓을 사용할 권한이 있어야 한다. 설치기는 호스트의 `/usr/bin/docker`와 `/var/run/docker.sock`만 사용한다. 컨테이너 내부 k3s는 `/usr/local/bin/k3s`에 있어야 한다. rootless 환경은 `/home/<사용자>/.kube/k3s.yaml`, `/run/user/<UID>/k3s/containerd/containerd.sock` 및 native 스냅샷을 사용한다.
   - 공식 묶음의 서명과 이미지 다이제스트를 검증한 뒤 컨테이너 ID, kube-system UID와 단일 k3s 노드를 확인한다. 설치 계획 승인 후 같은 대상인지 재확인하고 이미지 묶음을 표준입력으로 전송한다. cert-manager의 공개 이미지는 노드에서 직접 받는다.
4. Gmail 또는 Google Workspace에서 로그인할 수 있는 이메일을 사용한다. 실제 계정 소유는 Google 로그인에서 확인한다. 설치 대상, 최초 관리자, 버전, 구성과 검증 결과를 확인한다. `[Y/n]`에서 Enter 또는 `y`로 승인하고 `n`으로 취소한다. 입력이 끊기면 중단한다. 상세 설치 계획은 `tongctl init admin@example.org --verbose`로 확인한다. 최초 관리자 지정은 기존 권한을 바꾸지 않는다.

로컬 묶음을 쓰려면 현재 kubectl 컨텍스트를 확인하고 다음처럼 경로를 직접 지정한다. 이때 공식 묶음을 내려받지 않는다.

```sh
tongctl init admin@example.org --bundle ./bundle
```

메시지 프로필과 설치 권한은 별개다. 실제 배포판 이미지와 최초 신뢰 자료가 준비되지 않은 환경은 설치를 마칠 수 없다.

- 설치할 때마다 GitHub에서 tongmun, msgman, roleman, trman, frontman, gateman, auditman의 정식 릴리즈를 조회한다. 안정화 중에는 v0.0.1만 사용하고 초안과 사전 공개판은 제외한다. REST API 사용량 제한이나 누락된 서명으로 검증에 실패하면 설치를 중단한다.
- 각 저장소의 `release.json.sig`는 `release.json` 원문에 대한 Ed25519 서명이다. 내장 공개키(Base64)는 `g4T+VMPAswk1F76+EPqjL3GkkegEE/XfFLz7vsbv5vo=`이다. 의존 조건은 `=0.0.1` 또는 하한 포함·상한 제외 범위로 기술하고 Tangdown으로 호환성을 판단한다.
- 각 설치판의 `init.json`과 `image.tar`를 확인한다. 통문 서버 판은 PostgreSQL·최초 신뢰 구성·cert-manager 명세도 제공한다. 로컬 k3s에서는 사용자 캐시에 이미지 묶음을 받아 검사하고, 설치 승인 후 containerd에 가져온다. cert-manager 이미지는 Quay에서 받는다. Google OAuth 설정과 실사용자 로그인은 별도다.
- 초기 설치는 기존 자원을 자동 교체하지 않는다. 설치 후 TRMan 관리 대상의 갱신은 관리자의 별도 승인이 필요하다.
- 공용 PostgreSQL, cert-manager, 최초 신뢰와 관리자 등록 뒤 MsgMan 1개, RoleMan, 통문, TRMan, FrontMan, GateMan, AuditMan 일곱 개를 준비한다. 외부 공개나 선택 토문 설치, 수동 연결은 하지 않는다. 기존 관리자와 인증서, 데이터는 교체하지 않는다. 중단 시 아래 재실행 조건을 확인한다.
- 배포 묶음 루트의 `init.json`은 숫자 `version` 1과 객체 `components`를 가진다. 키는 `postgres`, `cert-manager`, `trust`, `msgman`, `roleman`, `tongmun`, `trman`, `frontman`, `gateman`, `auditman`이다. 각 항목의 `version`은 1.2.3 형태이고, `sha256`은 해당 파일 바이트의 소문자 16진수 64자이며, `images`는 파일에서 사용하는 모든 이미지의 레지스트리 포함 다이제스트 참조 배열이다. 태그는 허용하지 않는다. 루트 지문은 배포 담당자가 별도로 전달한 신뢰 가능한 값과 대조한다.
- 각 `<키>/k8s/init.json`은 미리 검토하고 오프라인에서 렌더링한 Kubernetes JSON이다. 최상위 항목은 `apiVersion: v1`, `kind: List`, `items`뿐이다. 인덱스 64 KiB, 구성별 8 MiB 이내이며 심볼릭 링크·중복 키·리소스 중복·외부 명세·임의 실행 명령을 허용하지 않는다. Secret 원문을 묶음에 넣지 않는다.
- 클러스터에는 Kubernetes 1.30 이상, NetworkPolicy가 작동하는 CNI, 동적 PVC 공급자, 공개 이미지에 대한 읽기 접근 또는 같은 다이제스트로 미리 적재한 이미지가 필요하다. 묶음에 고정한 cert-manager 릴리즈의 지원 범위도 확인한다. 로컬 `--bundle`은 명세 다운로드를 생략한다. 완전 오프라인이면 모든 노드에 이미지도 준비한다.

#### 최초 준비와 재실행

공식 묶음의 초기 관리자 등록 Job은 Kubernetes API에 접근해야 한다. 설치기는 기존 DNS 송신 정책을 보존하고 `tongmun/trust-bootstrap-apiserver` NetworkPolicy를 추가한다. `trust-bootstrap`의 앱과 Job 이름 라벨이 모두 일치하는 파드에서만 API Service의 TCP 443과 준비된 실제 API 주소별 HTTPS 포트로 송신을 허용한다. IPv4는 /32, IPv6는 /128 단위다. 설치 계정이 `default/kubernetes` Service와 해당 EndpointSlice 목록을 조회할 수 없거나 대상이 불명확하면 설치를 중단한다.

로컬 k3s에서는 검증한 OCI 묶음의 이미지 이름을 그대로 가져온다. 이전 판에서 PostgreSQL 시작 시 containerd가 `import-날짜@sha256:…` 이미지를 찾지 못했다면 k3s를 삭제하지 말고 수정판에서 같은 설정으로 다시 시도한다.

통합 묶음은 `tongmun-roleman-routes`에 용골이 생성한 서비스별 작업 명세를 포함한다. 설치기는 이 명세와 필수 작업을 대조한다. 설치 승인 직후 클러스터 UID를 다시 조회해 대상이 달라졌으면 변경 전에 중단한다. UID와 지문은 재입력할 필요가 없다. 로컬 묶음은 화면에 표시한 SHA256을 배포자가 제공한 값과 직접 대조한다.

1. 비공개 네임스페이스와 전용 PostgreSQL 역할·암호, 내부 CA·TLS 인증서, RoleMan 관리자 입력과 서비스별 신뢰 자료를 준비한다. 비밀은 실행 중 메모리에서 생성해 Kubernetes Secret으로 직접 전달한다. PostgreSQL 초기화 스크립트가 있는 Secret도 관리자만 읽을 수 있도록 보호한다.
2. PostgreSQL, cert-manager, 네임스페이스별 Issuer·Certificate와 신뢰 등록 Job을 준비한다. 공개 인증서에서 확인한 통문 위임 지문만 MsgMan에 고정한다. 승인된 최초 신원은 front·auditman 각 90일, verify-bootstrap 1시간이며 파일 권한은 없다. 이미 만료되거나 회수한 권한은 재실행으로 되살리지 않는다.
3. SQL 등록 이후 7개 서비스를 준비하고 매번 새 검증 Job으로 GateMan 경유 로그인 비활성 응답과 미인증 요청 차단, MsgMan·AuditMan 지정 명령 왕복 및 감사 상태 기록을 확인한다. 마지막에 각 서비스의 준비 상태를 다시 확인한다. 사전 준비 성공은 실제 관리자 인증이나 실사용 감사 완료를 뜻하지 않는다.
4. Google 클라이언트 등록과 실제 MFA, 운영 감사 센서 및 외부 공개는 별도 절차다. 비공개 초기 설치판은 Google 자격을 발급하지 않으며 로그인을 닫아 둔다. 새 설치에서 GateMan과 통문의 초기 검증 전용 Host는 `bootstrap.tongmun.invalid`다. 이 이름을 외부 DNS나 Google OAuth에 등록하지 않는다. 기존 설치의 불변 Secret은 유지한다. 실제 관리자 접근과 실감사 증거가 필요한 검증 모드는 별도로 유지한다.

재실행 시 같은 클러스터·관리자·묶음을 사용한다. Job 오류에는 해당 네임스페이스와 이름, Job 상태와 파드 종료 코드를 확인하는 조회 명령이 표시된다. 비밀이 포함될 수 있는 로그와 상태 메시지는 출력하지 않는다.

| 중단 지점 | 재실행 판단 |
|---|---|
| `tongmun/Job/trust-bootstrap` 또는 `msgman/Job/sql-bootstrap` 실패 확정 | 기존 Job의 이름이 고정돼 있어 같은 묶음으로 다시 시도해도 실패한 Job을 교체하거나 재실행하지 않는다. 기존 데이터와 신뢰 자료를 보존하고 운영자와 복구 계획을 확인한다. |
| `tongmun/Job/verify-bootstrap-…` 실패 | 원인을 해결한 뒤 재실행하면 새 이름의 검증 Job이 생성된다. 검증 권한이 만료되었다면 별도 승인이 필요하다. |
| Job 대기 중단 | 파드 실패 횟수만으로 Job의 최종 실패를 판단하지 않는다. 완료 여부를 먼저 확인한다. 완료된 고정 이름의 Job은 재실행 시 그대로 사용한다. |

초기 Secret 일부만 남은 경우와 위임 인증서가 달라진 경우에도 중단한다. 이전 수동 묶음은 여전히 운영자가 준비한 RoleMan DB·TLS, 관리자 입력, 작업 명세를 선행 확인하며 자동 생성을 수행하지 않는다.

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
| 명령 조회 | 새 목록에서 빠진 작업, 잘못된 입력, 응답 누락·추가 필드와 비밀값, 202·403 응답은 결과를 내지 않는다. 64비트 정수와 시각, null은 유지한다. |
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

### 비공개 설치용 통문 이미지 재조립

개발 중 통문 서버만 교체할 때는 저장소 루트에서 다음 명령을 사용한다. 첫 인자는 통문 서버의 용골 원본 저장소, 두 번째는 공식 공개키로 서명된 통문 설치판 디렉터리, 마지막은 아직 없는 작업 디렉터리다. `YONGL`에 호환되는 용골 실행 파일을 지정할 수 있다.

```sh
tools/private-image ../tongmun /path/to/signed/tongmun /path/to/new-build
tools/private-image-test ../tongmun /path/to/signed/tongmun /path/to/new-regression
```

- 서버와 설치 도구를 용골에서 각각 생성한다. 서버는 Linux amd64에서 `-ldflags='-X tongmun/pkg/login.bootstrapMode=private'`로 빌드한다. 초기 설정 단계에서 허용 이메일과 리디렉션만 있을 때 로그인을 닫은 채 내부 서비스가 준비된다. Google과 2단계 인증 설정은 그대로 유지한다.
- 서명 전에 OCI의 실제 /tongmun 실행 파일과 빌드 결과가 같은지 확인하고 ELF에 링크한 설정값을 읽는다. 심벌 제거, 링크 옵션 누락, 실행 파일 불일치 또는 예상하지 않은 이미지 구성은 거절한다. 설치 도구도 공식 통문 아카이브를 가져올 때 같은 설정값을 검사한다. 현재 컨텍스트에 이미 들어 있는 이미지에는 아카이브 검사가 적용되지 않으므로 반입 전 조립 단계 검증이 필요하다.
- 출력물은 작업 디렉터리의 `release/`에 있다. `local.pub`은 메모리에서 만든 일회 서명키의 공개키다. 비공개 조립본은 별도의 검증용 카탈로그에서만 사용하고, 공식 공개키나 릴리즈를 변경하지 않는다. 이 도구는 배포·이미지 반입·AWS 변경을 하지 않는다.
- 회귀 시험은 합성 입력으로 초기·부분·완전 설정을 구분하고, 링크 옵션 없는 대조 빌드의 초기 설정 실패와 서명 거부, 원본·교체 OCI와 실행 파일 일치, 해시와 양쪽 서명을 검사한다.
