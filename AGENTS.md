# stocks

소유자 한 사람만 쓰는 개인용 주식 리서치 서비스(시세를 공개·재배포하지 않는다). Go 서버(`cmd/server`, `internal/`)와 Vite + React + TypeScript 화면(`web/`). 소개는 `README.md`, 기능·데이터 출처·한계는 `docs/features.md`, 화면 구성과 캡처는 `docs/screens.md`, 분리 설계와 tailnet 접근은 `docs/design.md`, 모듈·수집기·API·환경변수는 `docs/architecture.md`, 테이블과 타입은 `docs/data-model.md`, 배포·이전 계획은 `docs/migration-plan.md`(설치·배포 스크립트는 `docs/deploy.md`, 컨테이너 배포와 옮기기는 `docs/container-cutover.md`, 소유자 단계는 `docs/owner-checklist.md`, 대시보드 정리는 `docs/dashboard-cleanup.md`), 디스코드 아침 요약은 `docs/discord-summary.md`, 계좌 세금 비교 계산기는 `docs/account-tax.md`, 자동투자 방침과 설계는 `docs/trading.md`가 기준이다. 필요한 절만 읽는다.

## 필수 규칙

- 이 저장소는 공개된다. 커밋·기록·스크린샷·테스트 자료에 비밀값(API 키, OAuth 토큰)과 개인정보(계좌, 보유 수량, 실제 이메일, 실제 시세 화면)를 넣지 않는다. 테스트 계정은 `a@example.com` 같은 예시 주소를 쓴다.
- 비밀값은 서버 환경변수로만 읽는다. 어느 `server.env`도 읽거나 출력하지 않는다. 키·토큰·상위 응답 본문·이메일은 로그에 남기지 않는다.
- 증권사 주문은 거래 게이트(모드·위험 한도·긴급 정지) 뒤에서만 낸다. 그 밖의 외부 연동은 조회만 하고 주문 경로를 부르지 않는다. 계좌 경로는 계좌·보유 화면의 조회 전용 권한 객체(`toss.Assets`: 보유 주식, 계좌 목록)만 부른다. 실주문(`live` 모드)은 소유자 승인 후 소유자가 직접 켠다(`docs/trading.md` 12절). 운영은 서버 안의 페이퍼 브로커(`internal/trading/paper.go`)만 주문을 받는다. 토스 주문 권한 객체(`toss.Trader`)는 배포 빌드의 `cmd/server/prod.go`에서만, 실주문 잠금(`docs/trading.md` 5절)이 모두 풀린 뒤에만 만든다. 주문 경로의 테스트는 가짜 토스 서버(`internal/brokerapi/toss/tosstest`)로만 하고 실제 토스 주문·계좌 API를 부르지 않는다.
- 스크린샷과 예시는 `STOCKS_DEMO=1`의 `-tags dev` 빌드로만 만든다(가상의 회사와 지어낸 수치). 증권사 약관이 시세 재배포를 금지한다(`docs/architecture.md` 5절).
- `-tags dev` 코드(`*_dev.go`, `dev.go`)는 배포 빌드에 들어가면 안 된다. dev 전용 경로·환경변수 이름을 일반 파일에 적지 않는다(CI가 실행 파일에서 찾는다).
- `docs/architecture.md` 6절의 기술 스택에 없는 의존성은 추가하기 전에 묻는다.
- 운영(ser8의 서비스, 운영 DB)은 요청받았을 때만 건드린다. 대시보드(`Eno74/dashboard`)의 코드·DB·환경 파일은 이 저장소의 작업에서 읽지도 쓰지도 않는다.
- 커밋·푸시·머지·배포는 사용자가 요청할 때만 한다. 커밋 메시지는 Conventional Commits 형식의 영어.

## 코드 규칙

- 표준 `net/http`만 쓴다. 경로 값은 `r.PathValue`. DB를 쓰는 핸들러는 그 패키지 서버 구조체의 메서드다.
- 오류는 `http.Error`로 보낸다: 입력 오류 400, 토큰·서명 없음 401(요약·디스코드 경로), tailnet 로그인·출처·CSRF 거부 403, 없음 404, 상위 API 실패 502, 미설정 503. JSON은 `shared.WriteJSON`.
- tailnet 로그인 확인·CSRF·응답 헤더는 `internal/auth` 한 곳에만 둔다. 새 라우트는 `auth.Authed`로 감싸고 `cmd/server/server_test.go`의 tailnet 로그인 필요 목록(`tailnetRoutes`)에 넣는다. 화면과 API는 tailscale serve가 닿는 Unix 소켓에서만 답하고, 루프백 TCP 포트는 요약 경로와 디스코드 인터랙션 경로 말고는 답하지 않는다(`docs/design.md` 4절). 봇의 `split` 명령이 쓰는 소켓(`STOCKS_SPLIT_SOCKET`)에는 분할 의심의 목록과 풀기 말고 다른 경로를 넣지 않는다.
- 의존 방향: `cmd/server` → `internal/auth`·`internal/stocks`·`internal/economy`·`internal/discord` → `internal/store`·`internal/shared`. `auth`와 `stocks`, `stocks`와 `discord`는 서로 import하지 않는다. 자동투자 패키지(`internal/trading`, `internal/brokerapi`)는 `docs/trading.md` 3절의 방향을 따른다.
- 웹 import 방향: `stocks` → `ui`·`layout` → `lib`. `lib`은 캐시 등록 지점(`lib/cache.ts`)에서만 `stocks`를 import한다. 자료를 가져오는 방법은 `bootstrap.ts`만 안다.
- 카드 배치(순서·폭)는 화면마다 `Grid`(`web/src/layout/Grid.tsx`)에 넘기는 행에 쓴다. 사용자가 바꾸는 배치는 두지 않는다.
- 데이터 모델을 바꾸면 `docs/data-model.md`, `internal/store/schema.sql`, `web/src/stocks/model.ts`를 같이 고친다. 응답 모양을 바꾸면 dev 빌드의 예시 데이터(`internal/stocks/demo_dev.go`)도 맞춘다.
- 식별자와 코드 주석은 영어, README와 문서는 한국어. README는 영어(`README.en.md`), 중국어(`README.zh.md`), 일본어(`README.ja.md`)도 있으니 사실을 바꾸면 넷을 같이 고친다.

## 검증

ser8에서는 운영 서비스와 기계를 같이 쓴다. 빌드·테스트는 `guard [-t 초] [-m MB] [-p 프로세스] -- 명령`으로 감싸고 `go test`에는 `-timeout`을 준다. `go test`는 `scripts/go-test.sh`로 돌린다: 시험의 임시 폴더를 `/dev/shm`에 두고 끝나면 지우며, 안에서 `guard`를 부르므로 밖에서 다시 감싸지 않는다.

- Go를 바꾸면: `gofmt -l .`(빈 출력), `go vet ./...`, `go vet -tags dev ./...`, `scripts/go-test.sh -timeout 10m ./...`, `scripts/go-test.sh -timeout 10m -tags dev ./cmd/... ./internal/auth/... ./internal/stocks/...`.
- 웹을 바꾸면: `npm --prefix web run compile`, `npm --prefix web test`, `npm --prefix web run lint`, `npm --prefix web run build`.
- 의존성(`go.mod`, `web/package-lock.json`)을 바꾸면 `node scripts/third-party-notices.mjs`로 `THIRD_PARTY_NOTICES.txt`를 다시 만든다.
- 화면을 바꾸면 예시 데이터로 띄워 브라우저에서 본다(`docs/features.md` '예시 데이터로 돌리기'). dev 빌드는 같은 기계의 브라우저에 tailnet 로그인을 붙여 준다.
- 서버는 dev 빌드로만 로컬에서 띄운다. 배포 빌드는 `STOCKS_TAILNET_LOGIN`과 `STOCKS_TAILNET_SOCKET` 없이는 시작하지 않는다.
- 핸들러 테스트는 코드 옆 `*_test.go`에서 `httptest`로 한다. 상위 API는 `httptest.NewServer`와 base-URL 환경변수 재정의로 대신한다. 네트워크를 쓰는 테스트는 두지 않는다.
