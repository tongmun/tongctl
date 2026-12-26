# 비공개 통문 이미지 서명 조건

## tangdown:주제

- 이 문서는 `policy` 의 `PrivateImage` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `초기 로그인 닫힘` 은 {value: 맥락["image"]["mode"], target: "private"} 를 기준으로 하는 `비교`.`Equals` 쓰는 규칙이다
- `실행 파일 불일치` 는 {value: 맥락["image"]["same"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다

## tangdown:사안

- `PrivateImage` 의 경우에
  1. `초기 로그인 닫힘` 은 일반 규칙이다
  2. `실행 파일 불일치` 는 예외 규칙이다
  3. `실행 파일 불일치` 이면 `초기 로그인 닫힘` 무효다
