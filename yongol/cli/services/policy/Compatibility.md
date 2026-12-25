# 설치 후보의 의존 판 호환성

정규판을 하한 및 상한과 각각 비교한 부호를 받는다. 범위는 하한을 포함하고 상한을 제외한다.
고정판은 두 경계가 같은 한 점이며 정확히 일치할 때만 상한 제외 규칙을 무효화한다.

## tangdown:주제

- 이 문서는 `policy` 의 `Compatibility` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `하한 충족` 은 {value: 맥락["version"]["lower"], target: 0} 를 기준으로 하는 `비교`.`IsAtLeast` 쓰는 규칙이다
- `상한 도달` 은 {value: 맥락["version"]["upper"], target: 0} 를 기준으로 하는 `비교`.`IsAtLeast` 쓰는 규칙이다
- `고정판 일치` 는 {value: 맥락["version"]["exact"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `ReleaseCompatible` 의 경우에
  1. `하한 충족` 은 일반 규칙이다
  2. `상한 도달` 은 예외 규칙이다
  3. `고정판 일치` 는 예외 규칙이다
  4. `상한 도달` 이면 `하한 충족` 무효다
  5. `고정판 일치` 이면 `상한 도달` 무효다
