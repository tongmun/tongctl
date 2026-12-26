# GateMan 배포 패치 재시도

## tangdown:주제

- 이 문서는 `policy` 의 `GatePatch` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `버전 충돌 확인` 은 {value: 맥락["patch"]["conflict"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `다른 배포 또는 구성` 은 {value: 맥락["patch"]["same"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `버전 변경 미확인` 은 {value: 맥락["patch"]["changed"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `첫 시도 아님` 은 {value: 맥락["patch"]["attempt"], target: 1} 를 기준으로 하는 `비교`.`NotEquals` 쓰는 규칙이다

## tangdown:사안

- `RetryGatePatch` 의 경우에
  1. `버전 충돌 확인` 은 일반 규칙이다
  2. `다른 배포 또는 구성` 은 예외 규칙이다
  3. `버전 변경 미확인` 은 예외 규칙이다
  4. `첫 시도 아님` 은 예외 규칙이다
  5. `다른 배포 또는 구성` 이면 `버전 충돌 확인` 무효다
  6. `버전 변경 미확인` 이면 `버전 충돌 확인` 무효다
  7. `첫 시도 아님` 이면 `버전 충돌 확인` 무효다
