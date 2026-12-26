# 현재 컨텍스트의 로컬 Docker k3s 이미지 가져오기

## tangdown:주제

- 이 문서는 `policy` 의 `Container` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `같은 대상` 은 {value: 맥락["container"]["same"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `단일 k3s 미확인` 은 {value: 맥락["container"]["single"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다

- `유일한 대상` 은 {value: 맥락["target"]["single"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `불확실한 대상` 은 {value: 맥락["target"]["known"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다

## tangdown:사안

- `AutoTarget` 의 경우에
  1. `유일한 대상` 은 일반 규칙이다
  2. `불확실한 대상` 은 예외 규칙이다
  3. `불확실한 대상` 이면 `유일한 대상` 무효다

- `ImportContainer` 의 경우에
  1. `같은 대상` 은 일반 규칙이다
  2. `단일 k3s 미확인` 은 예외 규칙이다
  3. `단일 k3s 미확인` 이면 `같은 대상` 무효다
