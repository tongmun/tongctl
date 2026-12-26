# 고급 설치 재개

## tangdown:주제

- 이 문서는 `policy` 의 `Remote` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `같은 원격 도메인` 은 {value: 맥락["remote"]["domain"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `다른 관리자 또는 묶음` 은 {value: 맥락["remote"]["owner"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `인증 설정 불일치` 는 {value: 맥락["remote"]["login"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `콜백 주소 확인` 은 {value: 맥락["callback"]["confirmed"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `리디렉션 목록 존재` 는 {value: 맥락["callback"]["present"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

- `이번 설치의 홈 확인` 은 {value: 맥락["completion"]["same"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `설치 기간 밖의 기록` 은 {value: 맥락["completion"]["current"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다

## tangdown:사안

- `ResumeRemote` 의 경우에
  1. `같은 원격 도메인` 은 일반 규칙이다
  2. `다른 관리자 또는 묶음` 은 예외 규칙이다
  3. `인증 설정 불일치` 는 예외 규칙이다
  4. `다른 관리자 또는 묶음` 이면 `같은 원격 도메인` 무효다
  5. `인증 설정 불일치` 이면 `같은 원격 도메인` 무효다

- `ConfirmCallback` 의 경우에
  1. `콜백 주소 확인` 은 일반 규칙이다
  2. `리디렉션 목록 존재` 는 예외 규칙이다
  3. `리디렉션 목록 존재` 이면 `콜백 주소 확인` 무효다

- `ConfirmInstallation` 의 경우에
  1. `이번 설치의 홈 확인` 은 일반 규칙이다
  2. `설치 기간 밖의 기록` 은 예외 규칙이다
  3. `설치 기간 밖의 기록` 이면 `이번 설치의 홈 확인` 무효다
