# EKS 전용 워커의 설치 조건

## tangdown:주제

- 이 문서는 `policy` 의 `Workers` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `워커 두 대` 는 {value: 맥락["workers"]["size"], target: 2} 를 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다
- `준비 수 불일치` 는 {value: 맥락["workers"]["ready"], target: 2} 를 기준으로 하는 `비교`.`NotEquals` 쓰는 규칙이다

## tangdown:사안

- `TwoWorkers` 의 경우에
  1. `워커 두 대` 는 일반 규칙이다
  2. `준비 수 불일치` 는 예외 규칙이다
  3. `준비 수 불일치` 이면 `워커 두 대` 무효다
