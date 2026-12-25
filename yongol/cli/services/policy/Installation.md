# 비공개 설치 완료 조건

## tangdown:주제

- 이 문서는 `policy` 의 `Installation` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `필수 서비스 준비` 는 {value: 맥락["init"]["ready"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `신뢰 미등록` 은 {value: 맥락["init"]["trusted"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `권한 미등록` 은 {value: 맥락["init"]["registered"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `실검증 미완료` 는 {value: 맥락["init"]["verified"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다

## tangdown:사안

- `InstallComplete` 의 경우에
  1. `필수 서비스 준비` 는 일반 규칙이다
  2. `신뢰 미등록` 은 예외 규칙이다
  3. `권한 미등록` 은 예외 규칙이다
  4. `실검증 미완료` 는 예외 규칙이다
  5. `신뢰 미등록` 이면 `필수 서비스 준비` 무효다
  6. `권한 미등록` 이면 `필수 서비스 준비` 무효다
  7. `실검증 미완료` 이면 `필수 서비스 준비` 무효다
