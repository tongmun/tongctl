# 고급 3의 필수 인증서 관리

## tangdown:주제

- 이 문서는 `policy` 의 `Bastion` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `원격 설치` 는 {value: 맥락["site"]["mode"], target: "remote"} 를 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다
- `클라우드 클러스터` 는 {value: 맥락["site"]["cloud"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `RequireCertMan` 의 경우에
  1. `원격 설치` 는 일반 규칙이다
  2. `클라우드 클러스터` 는 예외 규칙이다
  3. `클라우드 클러스터` 이면 `원격 설치` 무효다
