# 자동투자 방침과 설계

이 문서는 자동투자(전략이 주문을 내는 기능)의 방침과 설계를 적는다. **주문 코드는 아직 없다.** 들어온 것은 원장 표와 그 읽기·쓰기(`internal/trading`, 8절), 위험 검사(5절)·긴급 정지 상태 머신(6절)·주문용 장 시간 판정(7절)의 순수 함수뿐이고, 지금 서버는 증권사에서 시세만 조회하고 주문·계좌·잔고 경로를 부르지 않는다(`architecture.md` 2절·5절). 아래는 앞으로 단계별 PR이 따를 기준이며, 구현이 들어오면 그 PR이 해당 절을 실제 동작으로 고친다.

값이 "미정"인 것은 소유자가 아직 정하지 않은 것이다(9절). 정해지면 이 문서에 적는다.

## 1. 방침

- **주문은 거래 게이트 뒤에서만 낸다.** 게이트는 모드(`off`·`paper`·`mock`·`live`), 위험 한도, 긴급 정지 상태 세 가지이고, 주문 권한이 있는 증권사 클라이언트는 이 게이트를 거친 실행기만 받는다. 그 밖의 코드(시세 수집, 화면 API, 알림)는 지금처럼 조회만 한다.
- **실주문(`live`)은 소유자가 승인한 뒤 별도 단계로 켠다.** 그 전 단계(원장, 위험 검사, 페이퍼 브로커, 꺼진 채의 주문 어댑터)는 돈이 움직이지 않는다. 실주문을 켜는 PR은 이 문서의 다른 단계와 묶지 않는다.
- **증권사는 토스증권이다**(소유자 결정 2026-12-20). 토스는 모의투자 서버가 없으므로 모의 단계는 서버 안의 페이퍼 브로커로 하고, 주문 경로는 가짜 토스 서버(`httptest`) 테스트로 검증한다. 한국투자증권 모의투자(`mock`)는 선택이다.
- 상품은 현금 매수·매도뿐이다. 신용·미수·공매도·파생은 다루지 않는다.
- 개발 빌드(`-tags dev`)는 `live`를 만들 수 없다. 실주문 어댑터는 배포 빌드에서만 만들어진다.
- 계좌번호·잔고·보유 수량은 저장소(코드, 테스트, 문서, 스크린샷)에 넣지 않는다. 예시는 지어낸 계좌·종목·수치만 쓴다.

## 2. 흐름

```mermaid
flowchart LR
  data["시세·일봉·캘린더<br/>(internal/stocks, 토스)"]
  strat["전략<br/>순수 함수: 스냅샷 → 목표"]
  risk["위험 검사<br/>순수 함수: 한도·장 시간·정지 상태"]
  ledger[("원장 SQLite<br/>의도를 먼저 기록")]
  exec["실행기<br/>종목당 진행 중 의도 1개"]
  paper["페이퍼 브로커<br/>(서버 안 모의 체결)"]
  toss["토스 주문 어댑터<br/>주문 허용 목록"]
  kism["한투 모의 어댑터<br/>(선택, 모의 도메인 고정)"]
  recon["대사<br/>주문·보유·매수 가능 금액"]
  halt["긴급 정지<br/>상태 머신"]
  notify["디스코드 거래 채널"]

  data --> strat --> risk --> ledger --> exec
  exec --> paper
  exec --> toss
  exec --> kism
  toss -- "personal:order, GET /orders" --> recon
  paper --> recon
  recon --> ledger
  halt -.-> risk
  halt -.-> exec
  recon -- "불일치" --> halt
  ledger --> notify
  halt --> notify
```

- 전략과 위험 검사는 입출력 없는 순수 함수다. 같은 함수를 저장된 일봉으로 돌리면 백테스트, 실시간 스냅샷으로 돌리면 페이퍼·실전이다.
- 전략은 주문이 아니라 **목표**(종목별 목표 수량 또는 비중)를 낸다. 실행기가 현재 보유·미체결과의 차이를 주문 의도로 바꾼다. 재시작 뒤 같은 목표가 다시 나와도 차이만 주문하므로 같은 신호로 두 번 사지 않는다.
- 엔진 루프는 가격 알림 루프(`internal/stocks/stock_alerts.go`)의 방식을 따른다: 시세는 함수 값으로 주입, 정규장일 때만 판단, 보낸 뒤 DB에 기록.

## 3. 패키지와 의존 방향

```
cmd/server ─┬─> internal/stocks  ──┐
            ├─> internal/trading ──┼─> internal/brokerapi/{toss,kis}
            ├─> internal/auth      │
            └─> internal/discord   └─> internal/store, internal/shared
```

- `internal/brokerapi/toss`, `internal/brokerapi/kis`: `internal/stocks/stocks_toss.go`·`stocks_kis.go`에 있던 토큰 관리·호출 간격·호출·오류 처리를 옮겼다(공통 HTTP·오류는 `internal/brokerapi`). `cmd/server`가 클라이언트를 만들고 `stocks.New`에는 `Market()`만 넘긴다. 토스는 클라이언트당 유효 토큰이 하나라서 시세와 주문이 같은 토큰 관리자를 써야 하므로 두 쪽이 함께 쓰는 패키지에 둔다.
- 권한은 객체로 나눈다(같은 토큰, 다른 허용 목록):
  - `toss.Client.Market()`: 지금의 시세 경로 허용 목록, GET만. `internal/stocks`는 이것만 받는다.
  - `toss.Client.Trader(accountSeq)`: 주문 허용 목록(메서드와 경로), 계좌 헤더를 붙이는 유일한 곳. `cmd/server`가 모드가 `off`가 아닐 때만 만들어 `internal/trading`에 넘긴다.
- `internal/trading`은 `internal/stocks`를 import하지 않는다. 시세·일봉·캘린더는 `cmd/server`가 함수 값으로 넘긴다(디스코드 `post`, 알림 `quotes`를 넘기는 지금 방식).
- 라우트는 `/api/trading/*`이다. 예전에 거둬들인 `/api/stocks/portfolio`·`trades`·`accounts`·`rules`와 겹치지 않는다(`TestWithdrawnStockRoutesAreGone`는 그대로 둔다). 모두 `auth.Authed`로 감싸고 `cmd/server/server_test.go`의 세션 필요 목록에 넣는다.

### 허용 목록

| 대상 | 지금 | 바뀐 뒤 |
|---|---|---|
| 토스 시세 | `marketPaths`(`toss.Market`), GET | 그대로(`Market()`), 기존 테스트 유지 |
| 토스 주문 | 없음(거절) | `Trader()`만: `POST /api/v1/orders`, `POST /api/v1/orders/{id}/cancel`, `GET /api/v1/orders`, `GET /api/v1/orders/{id}`, `GET /api/v1/holdings`, `GET /api/v1/buying-power`, `GET /api/v1/sellable-quantity`, `GET /api/v1/commissions`, `GET /api/v1/market-calendar/{KR,US}`, `GET /api/v1/stocks/{symbol}/warnings`. 정정과 조건주문은 처음엔 열지 않는다. 계좌 헤더 값은 `TOSS_ACCOUNT_SEQ` 하나만 받는다 |
| 토스 웹소켓 | `trade:kr`, `trade:us` | 거래 모드일 때만 `personal:order`(그 계좌 하나)를 같은 연결의 선언에 더한다(계정당 연결이 2개뿐) |
| 한투 시세 | GET 고정, 경로 목록 없음 | 지금 쓰는 `/quotations/` 경로만 허용 |
| 한투 모의(선택) | 없음 | 모의 도메인 상수 고정과 단일 통로의 주소 단언, 모의 TR만. 실전 주문 TR은 코드에 없다 |

고정할 테스트: `Market()`은 주문·계좌 경로를 부르지 못한다. `Trader()`는 허용 밖 경로·메서드·다른 계좌 값을 토큰 발급 전에 거절한다. 모드가 `off`면 `Trader()`가 만들어지지 않는다. 배포 빌드의 기본 모드는 `off`다.

## 4. 증권사 어댑터

```go
// Broker is one account at one broker (or the paper simulator). It never retries an order on its
// own: the executor decides from the ledger.
type Broker interface {
	Name() string // "toss", "kis-mock", "paper"
	// Submit sends one order. clientOrderID is the ledger's key; brokers without idempotency
	// ignore it. An answer that does not settle the outcome is ErrOutcomeUnknown.
	Submit(ctx context.Context, o Order, clientOrderID string) (BrokerOrderID, error)
	Cancel(ctx context.Context, id BrokerOrderID) error
	Order(ctx context.Context, id BrokerOrderID) (OrderStatus, error)
	OpenOrders(ctx context.Context) ([]OrderStatus, error)
	Positions(ctx context.Context) ([]Position, error)
	BuyingPower(ctx context.Context, currency string) (Money, error)
	// Events streams order updates when the broker has them (Toss personal:order); nil otherwise.
	Events() <-chan OrderEvent
}
```

- 지원하지 않는 주문 종류·옵션은 근사하지 않고 `ErrNotSupported`로 거절한다.
- 오류는 두 가지로만 돌려준다: **확정 거절**(잔고 부족, 장 시간 아님, 가격 범위 밖, 거래 제한 같은 토스 4xx 코드)과 **결과 모름**(타임아웃, 5xx, 연결 끊김). 실행기는 이 둘만 본다.
- 토스 어댑터는 고액 주문 확인 값(`confirmHighValueOrder`)을 보내지 않는다. 1억 원 이상 주문은 증권사가 거절하는 바깥 안전망으로 남긴다.
- 페이퍼 브로커는 토스 실시간 체결가로 체결을 흉내 낸다(지정가는 체결가가 가격을 넘으면 체결, 시장가는 다음 체결가와 슬리피지). 수수료는 토스 수수료 API 값, 세금은 설정값이다.

## 5. 모드와 게이트

| 모드 | 주문이 가는 곳 | 돈 | 다음 모드로 넘어가는 기준 |
|---|---|---|---|
| `off` | 없음 | 없음 | 기본값 |
| `paper` | 서버 안 페이퍼 브로커 | 없음 | 미정(기간, 원장·대사 오류 0, 한도 동작 확인, 성과 기록) |
| `mock`(선택) | 한투 모의 서버 | 없음 | 어댑터 왕복 확인용. 초당 1건이라 전략 검증용은 아니다 |
| `live` | 토스 실계좌 | 있음 | 소유자 승인 후 별도 단계. 소액 한도부터 |

- **이중 잠금**: `live`는 `STOCKS_TRADING_MODE=live`(환경변수, 재시작 필요)와 웹의 '실주문 허용'(DB, 최근 로그인 세션과 CSRF)이 둘 다 켜져 있어야 한다.
- 환경변수의 모드는 **상한**이다. 웹은 `live → paper → off`로 내리기만 하고 올리지 못한다.

### 위험 한도

값은 모두 미정이다. 한도의 최대값은 환경변수(`STOCKS_TRADING_MAX_*`)에 두고, 웹은 그 안에서 조이기만 한다. 웹 세션만으로는 한도를 풀 수 없다. 검사 결과(통과·거절, 그때의 값과 한도)는 의도마다 원장에 남긴다.

검사는 `internal/trading`의 순수 함수다(`limits.go`, `risk.go`).

- `ResolveLimits`: 환경변수 상한과 `trading_limits` 행으로 지금 쓰는 한도를 만든다. 상한이 없는 키는 행이 있어도 **없는 한도**이고, 행은 상한보다 조일 때만 쓴다. 값이 클수록 조이는 키(쿨다운, 주문 창 여유)는 환경변수 값이 하한이다.
- `CheckLimit`: 웹이 한도를 저장하기 전에 부른다. 모르는 키, 상한 없는 키, 상한보다 느슨한 값은 `ErrLimit`.
- `CheckOrder(주문, 장부, 한도)`: 한 주문의 결과(`pass`·`reject`·`wait`), 보낼 수량, 요구하는 정지 상태와 그 이유, 검사마다 값·한도·통과를 돌려준다. 이 결과를 JSON으로 `trade_intents.risk`에 넣는다(없는 한도는 `null`). 장부(`Book`)는 실행기가 원장과 증권사에서 만들어 넘긴다: 지금 시각, 정지 상태, 판단에 쓴 체결가와 그 시각, 대상 종목, 거래 정지·매수 유의 여부, 그 통화의 투입액, 그 종목 보유, 오늘 손익, 고점 대비 손실, 오늘 주문 수, 그 종목 마지막 의도 시각.
- **없는 한도는 막는다.** 한도가 필요한 검사는 한도가 없으면 실패하므로, 소유자가 상한을 정하기 전에는 어떤 주문도 통과하지 않는다. 없는 한도로는 정지 상태를 올리지 않는다.
- 금액은 키가 정한 통화이고 비율은 주문 통화의 운용 자금(`capital_krw`·`capital_usd`) 대비다. 수량은 1주 단위다.

| 한도 | `trading_limits.key` | 값 | 넘으면 |
|---|---|---|---|
| 운용 자금 상한(총 투입) | `capital_krw`, `capital_usd` | 미정 | 매수를 들어가는 주 수로 줄이고, 1주도 안 들어가면 거절. 없으면 모든 주문 거절 |
| 주문 1건 금액 상한 | `order_amount_krw`, `order_amount_usd` | 미정 | 거절(매수·매도 모두) |
| 종목 비중 상한 | `position_weight`(0~1) | 미정 | 매수를 들어가는 주 수로 줄이고, 1주도 안 들어가면 거절 |
| 가격 범위(직전 체결가 대비 지정가) | `price_band`(비율) | 미정 | 거절 |
| 일 손실 한도(실현+평가) | `daily_loss`(비율) | 미정 | 닿으면 매수 거절, 매도는 통과, `REDUCING` 요구 |
| 기간 손실 한도(고점 대비) | `drawdown`(비율) | 미정 | 닿으면 모두 거절, `HALTED` 요구 |
| 일 주문 수 상한 | `daily_orders` | 미정 | 넘으면 거절, `REDUCING` 요구(짧은 시간 반복 주문은 증권사 매매 제한 사유) |
| 같은 종목 재주문 쿨다운 | `cooldown_min`(분) | 미정 | 대기(`wait`). 다른 검사가 실패하면 거절 |
| 데이터 신선도(판단에 쓴 시세의 나이) | `quote_age_sec`(초) | 미정 | 거절, `REDUCING` 요구. 미래 시각의 시세도 나이로 본다 |
| 주문 종류 | `market_orders`(1 허용, 0 금지) | 미정(시장가 허용 여부) | 시장가 거절. 지정가만이면 0 |
| 주문 창 | `window_open_min`, `window_close_min`(분) | 미정 | 창 밖이면 거절(7절 '장 시간과 휴장일') |
| 대상 종목 | (한도 아님, 장부의 목록) | 미정(소유자가 고른 목록만) | 거절(매수·매도 모두) |
| 거래 정지·매수 유의 | (한도 아님, 토스 종목 정보) | — | 거래 정지는 모두 거절, 매수 유의는 매수 거절 |

- 요구한 정지 상태는 주문의 결과와 따로 돌려준다(매도는 통과하면서 `REDUCING`을 요구할 수 있다). 호출자가 6절의 `ApplyHalt`로 건다.

## 6. 긴급 정지

상태는 셋이다: `ACTIVE`(정상), `REDUCING`(신규 매수 정지, 청산·취소만), `HALTED`(모든 주문 정지, 미체결 전량 취소 시도).

| 거는 방법 | 어디서 | 풀기 |
|---|---|---|
| 웹 '정지' | `POST /api/trading/halt`(세션과 CSRF) | 웹 '재개': 최근 로그인 세션, CSRF, 대사 통과 |
| 디스코드 `/halt`(선택, 미정) | HTTP 인터랙션 엔드포인트, Ed25519 서명 검사(표준 `crypto/ed25519`). 정지만 할 수 있다 | 웹만 |
| 자동 | 손실 한도, 대사 불일치, 결과 모르는 주문, 증권사 오류 연속, 시세 끊김, 토큰 폐기 반복, 시계 어긋남 | 웹만(원인 확인 후) |
| 서버 시작 | 서버는 늘 `HALTED`로 뜬다 | 대사가 통과하면 저장된 상태로 돌아감(정지였으면 정지 그대로) |
| 환경변수 | `STOCKS_TRADING_MODE=off`와 재시작 | 환경변수 |
| 증권사 쪽(최후) | 토스 WTS에서 Open API 키 삭제·재발급 또는 허용 IP 삭제 → 모든 호출 403 | 키 재발급·IP 재등록 뒤 환경변수 교체 |
| 컨테이너 | `systemctl --user stop stocks` | 시작 |

- 정지 상태는 DB(`trading_state`)에 있어 재시작해도 남는다. 바뀔 때마다 감사 기록(`trading_audit`)과 디스코드 알림을 남긴다.

전이 규칙은 `internal/trading/halt.go`의 순수 함수 `NextHalt`이고, `Ledger.ApplyHalt`가 저장된 상태를 읽고 규칙대로 바꾼 뒤 같은 트랜잭션에서 감사 행을 더한다(모드는 그대로).

- **조이기**(`ACTIVE` → `REDUCING` → `HALTED` 쪽): 웹과 서버 자신(`auto`)은 어느 쪽으로든, 디스코드는 `HALTED`로만. 감사 동작은 `HALTED`면 `halt`, `REDUCING`이면 `reduce`.
- **풀기**(재개): 웹만, 최근 로그인 세션이고 마지막 대사가 통과했을 때만. `HALTED`에서 `REDUCING`으로 푸는 것도 재개다. 감사 동작은 `resume`.
- 같은 상태로의 요청은 아무것도 쓰지 않는다(같은 자동 사유가 되풀이돼도 감사 행이 쌓이지 않는다). 허용되지 않는 요청은 `ErrHalt`.
- 자동 사유(`HaltTrigger`)와 요구 상태: 일 손실(`daily_loss`), 일 주문 수(`daily_orders`), 시세 오래됨(`stale_quotes`)은 `REDUCING`; 기간 손실(`drawdown`), 대사 불일치(`reconcile_mismatch`), 결과 모르는 주문(`unknown_order`), 증권사 오류 연속(`broker_errors`), 토큰 폐기 반복(`token_revoked`), 시계 어긋남(`clock_skew`)은 `HALTED`. 자동 사유의 이름이 `reason`에 남는다.
- `StartupHalt(저장된 상태, 대사 통과)`: 서버가 뜬 뒤 쓰는 상태. 대사가 통과하기 전에는 `HALTED`, 통과하면 저장된 상태. DB에는 쓰지 않는다.
- `Halt.Allows(방향)`: `ACTIVE`는 매수·매도, `REDUCING`은 매도만, `HALTED`는 없음. 취소는 늘 된다.
- 서버에 들어갈 수 없을 때를 위해 증권사 쪽에서 끄는 법을 `owner-checklist.md`에 한 줄로 둔다(실주문 단계에서).

## 7. 주문 실행 규칙

### 중복 방지

1. **의도를 먼저 기록한다.** 실행기는 `trade_intents`에 `state=submitting`과 고유 `client_order_id`로 행을 넣고 커밋한 뒤에만 보낸다.
2. **종목당 진행 중 의도는 하나다.** `(broker, symbol)`에 진행 중 상태로 부분 고유 인덱스를 건다. 토스의 `409 opposite-pending-order-exists`도 이것으로 피한다.
3. **결과를 모를 때**: 토스는 같은 `clientOrderId`와 같은 본문을 10분 안에 다시 보내면 처음 결과를 돌려준다(`409 request-in-progress`면 잠시 뒤 다시). 10분이 지나면 같은 값도 새 주문이 되고 주문 조회 응답에 `clientOrderId`가 없어 맞춰 볼 수 없으므로, 그 종목을 `stuck`으로 막고 알린다. 소유자가 주문 내역을 확인하고 풀 때까지 그 종목은 주문하지 않는다. 한투는 재전송하지 않고 당일 주문 체결 조회로 맞춰 보며, 하나로 정해지지 않으면 같은 방식으로 막는다.
4. 프로세스는 하나다(컨테이너 하나, SQLite 하나). 토스 토큰도 이 서버 하나만 받는다.

### 장 시간과 휴장일

- **모르면 닫는다.** 휴장일 표(`internal/shared/calendar.go`)에 그해가 없으면 주문하지 않는다. 조회용 판정(`internal/stocks/market_calendar.go`)은 표에 없는 해의 평일을 모두 거래일로 치므로, 주문용 판정(`internal/trading/session.go`)은 따로 둔다. 두 판정은 같은 표를 쓴다.
- `OrderSession(시장, 시각)`: 그 시장 날짜의 연속 매매 구간. 국내 09:00~15:20(15:20~15:30 종가 단일가는 뺀다, 시가 단일가는 09:00 전), 미국 09:30~16:00(뉴욕). 주말, 휴장일, 표에 없는 해, 모르는 시장은 닫힘이다.
- 시간이 바뀌는 날은 같은 파일의 표(`KRXSpecialHours`, `NYSESpecialHours`)에 적는다: 국내 그해 첫 거래일(10:00 개장), 수능일(10:00~16:30), 미국 조기 폐장일(13:00). 수능일은 거래소가 발표하면 더한다(2027년 수능일은 아직 없다).
- 주문 창(`OrderWindow`)은 `OrderSession`을 `window_open_min`(개장 뒤)과 `window_close_min`(마감 전)만큼 줄인 것이다. 둘 중 하나라도 없으면 닫힘이다. 두 시장이 같은 값을 쓴다. 조사 보고서 제안은 국내 09:05~15:15, 미국 09:35~15:45(개장 뒤 5분, 마감 전 국내 5분·미국 15분)이라 한 값으로는 마감 전 15분이면 국내가 15:05에 닫힌다.
- 저장소의 KRX·NYSE 표와 토스 장 운영 캘린더가 둘 다 열려 있다고 해야 연다. 어긋나거나 캘린더를 못 받으면 그날은 주문하지 않고 알린다(토스 캘린더 교차 확인은 주문 어댑터 단계, 9절 8단계).
- 정규장 외 거래(국내 NXT 프리·애프터, 미국 프리·애프터·주간거래): 미정. 정하기 전에는 정규장만.
- 거래 정지 종목(토스 종목 정보의 `krxTradingSuspended`·`nxtTradingSuspended`, 매수 유의사항)은 주문하지 않는다.
- 미국 서머타임은 지금처럼 `America/New_York` 시간대로 계산한다.

## 8. 원장, 키, 복구, 알림

### 원장 표

표는 `internal/store/schema.sql`에 있고 열과 규칙은 `data-model.md` 2절이 기준이다. 읽기·쓰기는 `internal/trading`의 `Ledger`(`ledger.go`)가 한다. 아직 부르는 곳은 없고, 웹 타입은 화면 API(9절 6단계)와 함께 만든다. 계좌번호와 잔고 원문은 넣지 않는다.

| 표 | 내용 |
|---|---|
| `trading_state` | 한 행: 모드, 정지 상태, 이유, 바꾼 시각과 주체 |
| `trading_limits` | 한도 키와 값(환경변수 최대값 이하만), 바꾼 시각 |
| `trade_signals` | 전략 이름·버전, 기준 시각, 종목, 목표, 판단 근거(JSON: 쓴 지표 값) |
| `trade_intents` | `client_order_id`(고유), 신호, 브로커, 모드, 종목·시장·방향·주문 종류·수량·지정가·예상 금액, 상태(`submitting`·`accepted`·`partially_filled`·`filled`·`canceled`·`rejected`·`unknown`·`stuck`), 증권사 주문 ID, 위험 검사 결과 |
| `trade_order_events` | 추가만(UPDATE·DELETE를 트리거로 거부, `stock_theses`와 같은 방식): 시각, 의도, 종류(보냄·접수·부분체결·체결·거절·취소·결과 모름·`stuck`·대사), 누적 체결 수량·평균가, 증권사 주문 ID·`requestId`, 오류 코드. 이벤트를 더하면 같은 트랜잭션에서 의도의 상태가 바뀐다 |
| `trade_positions_daily` | 거래일 마감 스냅샷: 종목별 수량·평균단가·종가·출처(증권사·페이퍼) |
| `trade_pnl_daily` | 실현·평가 손익, 수수료, 세금, 운용 자금 대비 비율 |
| `trading_audit` | 추가만: 모드·한도·정지·재개·`stuck` 풀기, 주체(웹·디스코드·자동), 웹이면 계정과 세션 ID 해시 |

- 신호·의도·이벤트·감사는 지우지 않는다(트리거). 의도는 상태와 증권사 주문 ID만 바뀌고, 끝 상태(`filled`·`canceled`·`rejected`)는 더 바뀌지 않는다.
- 원장은 지금의 일일 백업(`VACUUM INTO`)에 같이 들어간다. 세금·분쟁용 원본은 증권사 거래 기록이고 우리 원장은 운영용이다. 장기 보관용 내보내기는 미정이다.
- 되돌리기: 원장 표는 다른 표를 참조하거나 바꾸지 않는 새 표뿐이다. 원장을 넣은 커밋을 되돌리면 새 DB에는 생기지 않고, 이미 만든 DB에는 빈 표로 남는다. 지우려면 서비스를 멈추고 `DROP TABLE`을 `trade_order_events`, `trade_intents`, `trade_signals`, `trading_audit`, `trading_state`, `trading_limits`, `trade_positions_daily`, `trade_pnl_daily` 순서로 한다(트리거·인덱스는 함께 지워진다).
- 로그(stdout)에는 의도 ID, 상태, 토스 `error.code`·한투 `msg_cd`만 남긴다. 금액·수량·계좌 헤더 값은 로그에 쓰지 않는다.

### 키와 계좌 정보

- 서버 환경변수로만 읽는다(`architecture.md` 4절, 운영 환경 파일). 새 이름(예정): `STOCKS_TRADING_MODE`, `STOCKS_TRADING_MAX_*`, `TOSS_ACCOUNT_SEQ`, `STOCKS_DISCORD_TRADE_CHANNEL_ID`. 선택 기능을 쓸 때만: `KIS_MOCK_APP_KEY`·`KIS_MOCK_APP_SECRET`·`KIS_MOCK_ACCOUNT_NO`(한투 모의), `STOCKS_DISCORD_PUBLIC_KEY`(디스코드 정지). `deploy/server.env.example`에는 이름과 빈 값만 둔다.
- 토스에는 조회 전용 키가 없다. 서버의 토스 키는 지금도 주문할 수 있는 키이고, 자동투자 코드는 키의 권한을 늘리지 않고 주문하는 코드 경로를 더한다. 허용 목록·모드 게이트·위험 검사는 **버그를 막는 장치**이며 서버 장악은 막지 못한다. 그때는 6절의 증권사 쪽 정지를 쓴다.
- 토스 키는 이 서버 전용이다. 같은 키를 다른 도구에서 쓰면 토큰이 서로 폐기되어 주문 중에 끊긴다.
- 한투 계좌번호는 한투로 주문하지 않으면 넣지 않는다.
- 공개하고 싶지 않은 전략 파라미터는 코드가 아니라 DB나 환경변수에 둔다.

### 재시작 때 복구

서버는 `HALTED`로 뜬 뒤 다음을 차례로 한다.

1. 원장의 진행 중 의도(`submitting`·`unknown`·`accepted`·`partially_filled`)를 읽는다.
2. 증권사의 미체결(`GET /orders?status=OPEN`), 보유(`/holdings`), 매수 가능 금액을 받는다.
3. `submitting`·`unknown`은 10분 안이면 같은 `clientOrderId`로 다시 요청해 결과를 확정하고, 넘었으면 `stuck`으로 둔다.
4. 원장의 봇 몫 보유와 증권사 보유를 비교한다. 증권사 보유가 봇 몫보다 적으면 불일치로 보고 정지를 유지하고 알린다.
5. 웹소켓에 `personal:order`를 다시 선언하고, 끊겼던 동안의 변화는 `GET /orders`로 메운다.
6. 모두 맞으면 저장된 정지 상태로 돌아간다.

- 재시작하면 토스 토큰을 새로 받아 이전 토큰이 폐기된다. 프로세스가 하나라 문제없지만, 배포(재시작)는 장 중에 하지 않는다(실주문 단계에서 `deploy.md`에 추가).
- 수동 보유와 봇 보유가 한 계좌에 섞이면 4번이 어려워진다. 전용 계좌를 쓸지 봇 장부(봇이 산 수량만 판다)로 나눌지는 미정이다.

### 알림

- 지금의 주식 전용 디스코드 봇(`STOCKS_DISCORD_BOT_TOKEN`)으로 거래 전용 채널(`STOCKS_DISCORD_TRADE_CHANNEL_ID`)에 보낸다.
- 보낼 것: 장 시작 전 오늘 계획(목표와 예상 주문), 주문 접수·체결·거절·결과 모름·`stuck`, 손실 한도 접근과 도달, 정지·재개(주체 포함), 대사 불일치, 장 마감 뒤 일일 보고(손익·수수료·원장 건수).
- 금액 표시: 미정(금액 그대로 또는 운용 자금 대비 비율). 계좌 정보는 보내지 않는다.
- 알림 전송 실패로 주문을 멈추지는 않는다. 정지 알림이 연속으로 실패하면 웹 상태에 표시한다.

### 화면이 받을 API (계약만)

`GET /api/trading/status`(모드, 정지 상태와 이유, 오늘 손익 비율, 한도 사용률), `POST /api/trading/halt`, `POST /api/trading/resume`(최근 로그인), `GET /api/trading/intents?date=`, `GET /api/trading/positions`(봇 몫 보유), `GET /api/trading/signals`, `GET`·`PUT /api/trading/limits`(조이기만), `GET /api/trading/events`(감사). dev 빌드 예시 데이터는 지어낸 계좌·종목으로 만든다.

## 9. 진행 순서와 정할 것

PR 하나에 한 단계씩, 돈이 움직이지 않는 것부터 한다.

| 순서 | 내용 | 돈 |
|---|---|---|
| 0 | 이 문서와 방침 문구 | 없음 |
| 1 | 한투 시세 경로 허용 목록 | 없음 |
| 2 | 증권사 클라이언트를 `internal/brokerapi`로 분리, `Market()` 권한 객체(동작 변화 없음) | 없음 |
| 3 | 거래 원장 표 | 없음 |
| 4 | 위험 검사, 긴급 정지 상태 머신, 주문용 장 시간 판정(순수 함수) | 없음 |
| 5 | 엔진, 실행기, 페이퍼 브로커, `STOCKS_TRADING_MODE=off\|paper`, 첫 전략 | 없음 |
| 6 | `/api/trading/*`, 거래 알림, dev 예시 데이터 | 없음 |
| 7 | 같은 전략으로 저장된 일봉 리플레이(백테스트) | 없음 |
| 8 | 토스 주문 어댑터(꺼진 채, 가짜 토스 서버 테스트만, `live` 모드 없음) | 없음 |
| 선택 | 한투 모의 어댑터(`mock`), 디스코드 `/halt` | 없음 |
| 마지막 | **실주문 켜기**: `live` 모드와 이중 잠금, 소액 한도, 운영 체크리스트. 소유자 승인 후 별도 단계 | 있음 |

정한 것: 증권사는 토스(2026-12-20), 돈이 움직이지 않는 준비 작업 시작(2026-12-20), 이 방침 문구(2026-12-20).

미정(소유자가 정한다): 전용 계좌 여부, 대상 시장(국내·미국)과 종목 범위, 전략 방향, 주문 빈도, 완전 자동과 반자동(제안 후 승인), 5절 위험 한도 값, 모드 전환 기준, 시장가 허용, 정규장 외 거래, 미국 주식용 달러 준비(토스 Open API는 자동 환전이 없다), 증권사 쪽 조건주문 손절 사용, 디스코드 정지 허용, 알림의 금액 표시, 한투 모의 사용, 원장 장기 보관.
