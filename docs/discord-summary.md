# 디스코드 아침 요약과 알림

한국 장이 열리는 날(KRX 거래일) 아침에 소유자의 디스코드 채널 하나로 요약 메시지 한 개를 보내고, 정규장 동안에는 소유자가 정한 가격 알림과 가설 목표 근접 알림을, 관심 종목에 중요한 공시가 나오면 그 공시를 같은 채널로 보낸다. 서버 프로세스 안에서 돌고(새 서비스·크론 없음) 디스코드 REST API(`POST /channels/{id}/messages`, 봇 토큰)로 보내기만 한다. 게이트웨이 상시 접속과 슬래시 명령은 없다. 코드는 `internal/stocks/morning_summary.go`(요약의 내용·일정·전송 기록), `internal/stocks/stock_alerts.go`(알림 설정 API·확인·전송 기록), `internal/stocks/stock_filing_alerts.go`(중요 공시 알림), `internal/stocks/market_calendar.go`(KRX·NYSE 휴장일과 정규장 시간), `internal/discord`(전송), 연결은 `cmd/server/discord.go`.

## 하는 일

- **언제**: 서울 시각 `STOCKS_DISCORD_SUMMARY_TIME`(기본 `08:30`)부터 한 시간 안에, KRX 거래일에 한 번. 주말과 KRX 휴장일(공휴일·대체공휴일·근로자의 날·선거일·연말 휴장)에는 보내지 않는다. 서버가 그 한 시간 동안 내내 꺼져 있었으면 그날은 건너뛴다.
- **한 번만**: 보낸 날의 서울 날짜를 DB(`discord_summaries`)에 남긴다. 서버를 다시 시작해도 같은 날 두 번 가지 않는다. 보낸 뒤 기록 전에 서버가 죽으면 그날 한 번 더 갈 수 있다(기록이 보낸 다음이라서).
- **실패**: 디스코드가 429면 기다리라는 만큼(30초까지), 5xx나 연결 실패면 2초·4초 뒤 다시 보내 모두 세 번까지 해 본다. 그래도 안 되거나 다른 4xx면 로그 한 줄(`morning summary not sent: discord: status 403 (code 50013)`처럼 상태와 디스코드 오류 번호만)을 남기고 그 프로세스는 그날 다시 보내지 않는다. 서비스는 그대로 돈다. 토큰·채널 ID·메시지 내용·종목은 로그에 남기지 않는다.
- **내용**(이미 있는 자료만):
  - 관심 종목(최대 20개, 관심 종목 순서): 이름, 가격, 전일 대비 등락률, 등급. 대시보드 요약 카드와 같은 `GET /api/summary`의 내용(`design.md` 7절)이다. 토스 키가 있으면 토스 시세, 없으면 저장된 마지막 종가. 시장 날씨와 가격 기준 시각을 같이 적는다.
  - 새 공시: 관심 종목의 공시 중 지난 요약을 보낸 뒤 나온 것(첫 요약은 전 거래일 요약 시각부터, 길어도 7일). 국내(DART)는 날짜만 있어 오늘 날짜의 공시는 다음 요약에 나온다. 저장본이 1시간보다 오래된 종목은 보내기 전에 다시 받는다(모두 합쳐 3분까지). 추정한 실적 발표일은 공시가 아니라 넣지 않는다.
  - 가설 판정: 달성·기한 만료로 판정된 가설 중 아직 알리지 않은 것(`discord_summary_theses`). 첫 요약 전에 이미 판정된 오래된 가설은 알린 것으로 치고 보여 주지 않는다. 판정 칸 아래에는 소유자의 가설 성적표 전체 한 줄을 붙인다(`누적 적중 7/12건 (58%) · 평균 +4.2% · 지수 대비 +1.3%p (9건)`, 웹 '가설 성적표'와 같은 계산, `architecture.md` 2절). 판정 칸이 없는 날은 붙이지 않는다. 새 환경변수는 없다.
  - AI 공시 요약: `STOCKS_DEEPSEEK_API_KEY`가 있을 때만. 보내기 전에 그날의 공시 AI 요약이 아직 돌지 않았으면 먼저 돌리고(`architecture.md` 2절 '공시 AI 요약', 기본 08:00에 이미 돈다), 지난 요약을 보낸 뒤 쓴 요약을 요약마다 한 줄(`**종목** 첫 줄 · 둘째 줄 · 셋째 줄`)로 '새 공시' 다음 칸에 붙인다. 칸 아래에는 DeepSeek이 공시 제목만 보고 쓴 요약이라 틀릴 수 있다고 적는다. 원문 링크는 같은 메시지의 '새 공시'와 종목 탭 'AI 요약' 카드에 있다. 다른 칸을 다 담고 남은 자리(1,500자까지) 안에서 자르고 남은 자리가 없으면 뺀다.
  - 관심 종목이 없으면 "관심 종목이 없습니다."만 보낸다. 새 공시·판정이 없으면 그 부분을 뺀다. 길면 디스코드 한도(embed 4096자, 메시지 6000자) 안에서 자르고 "외 N건"을 붙인다. 멘션은 막혀 있다(누구도 호출하지 않는다).
- **휴장일 표**: `internal/stocks/market_calendar.go`에 해마다의 KRX 휴장일과 NYSE 휴장일을 적어 둔다(지금 2026·2027년). 표에 없는 해는 평일을 모두 거래일로 보고 로그에 한 줄 남긴다(`no KRX holiday list for 2028 …`, `no NYSE holiday list for 2028 …`). 거래소가 다음 해 휴장일을 내면(KRX는 12월), 또는 임시공휴일이 생기면 한 줄 더한다. 웹의 시장 일정(`web/src/stocks/marketSchedule.ts`)에도 같은 표가 있다.

## 가격·가설 알림

아침 요약과 같은 봇·채널로 보낸다. 새 환경변수는 없다. 설정은 웹에서 소유자만 한다: 종목 탭 '가격 알림' 카드에서 가격을 더하고 지우며, 홈 '디스코드 알림' 카드에서 모든 가격 알림과 가설 근접 거리를 본다(`/api/stocks/alerts`, `architecture.md` 3절).

- **언제 보나**: 시장마다 정규장에만 1분마다 본다. 국내 종목은 KRX 거래일 09:00~15:30(서울), 미국 종목은 NYSE 거래일 09:30~16:00(뉴욕, 서머타임은 시간대가 맞춘다). 장 전·장 후·NXT 거래 시간에는 보지 않는다. NYSE의 13:00 조기 폐장일도 16:00까지 보지만 그 뒤에는 가격이 움직이지 않는다.
- **시세**: 화면과 같은 토스 현재가 경로(`stocksService.quotes`, 15초 캐시)로 그 시장의 알림 종목과 진행 중인 가설 종목을 한 번에 묻는다. 토스 키가 없으면 알림은 꺼진다(설정은 저장된다).
- **가격 알림**: 종목과 가격 하나. 방향은 저장할 때 서버가 받은 현재가로 정한다. 현재가보다 높으면 '이상'(올라서 닿으면), 낮으면 '이하'(내려서 닿으면)이고 현재가와 같으면 받지 않는다. 계정마다 50개까지다.
- **가설 목표 근접**: 진행 중인 가설마다, 지금 가격에서 목표가까지 남은 폭(지금 가격 대비)이 정한 거리(기본 3%, 0~20%, 0이면 끔) 안에 들거나 목표를 넘으면 알린다. 분할 뒤의 가격은 판정과 같은 방법(기준 종가 `anchor_date`·`anchor_close`와 저장된 분할 `stock_splits`)으로 작성 시점 기준으로 되돌린다. 장중 시세라 알림이 가도 판정은 그대로 종가로 한다.
- **한 번만**: 알림은 닿을 때 한 번 간다. 간 알림은 가격이 기준에서 1% 넘게 되돌아가야(이상 알림이면 기준의 99% 아래, 이하 알림이면 101% 위, 가설은 정한 거리 + 1%p 밖) 다시 켜지고, 그 뒤 다시 닿으면 또 간다. 기준 근처에서 오르내려도 메시지가 쌓이지 않는다. 상태는 DB(`stock_price_alerts.armed`, `discord_thesis_alerts`)에 있어 다시 시작해도 같은 알림을 되풀이하지 않는다.
- **메시지**: 한 번 볼 때 간 알림을 모두 한 메시지에 담는다('가격 알림 N건', '가설 목표 근접 N건'). 멘션은 막혀 있고 길면 아침 요약처럼 "외 N건"으로 자른다.
- **실패**: 전송이 실패하면(재시도 뒤) 로그 한 줄(`alerts not sent: discord: status 403 (code 50013)`처럼 상태와 오류 번호만)을 남기고 아무것도 기록하지 않은 채 15분 쉬었다가 다시 본다. 그때 아직 조건이 맞으면 그때 보낸다. 보낸 뒤 기록이 실패하면(`alerts sent, not recorded`) 똑같이 15분 쉬고, 그 뒤 같은 알림이 한 번 더 갈 수 있다. 성공하면 `alerts sent: 1 price, 0 thesis`처럼 건수만 남긴다. 종목·가격·메시지 내용은 로그에 남기지 않는다.

## 중요 공시 알림

관심 종목(아침 요약과 같은 앞의 20개)에 중요한 공시가 나오면 아침 요약을 기다리지 않고 바로 같은 봇·채널로 보낸다. 새 환경변수와 설정은 없다. 디스코드가 켜져 있으면 돌고, 국내 공시는 공시 타임라인처럼 `DART_API_KEY`가 있어야 받는다. 알린 공시도 다음 아침 요약의 '새 공시'에 그대로 나온다.

- **중요한 공시**: 받을 때 출처의 공시 유형으로 정한다(`dartImportant`, `edgarImportant`). 공시 API의 `important`가 그 표시다.
  - DART: 정기공시(사업·반기·분기보고서)와 주요사항보고서(유상증자·무상증자·감자·합병·분할·자기주식·사채 발행·소송·부도·회생 등) 전부, 그리고 거래소 공시 중 제목에 실적, 손익구조, 공급계약, 유상증자, 무상증자, 감자, 합병, 분할, 자기주식, 소각, 배당, 전환사채, 신주인수권부사채, 교환사채, 최대주주변경, 공개매수, 조회공시, 매매거래정지, 관리종목, 상장폐지, 불성실공시, 횡령, 배임, 소송, 부도, 회생, 영업정지가 들어간 것. 첨부만 더하거나 고친 공시(`[첨부추가]`, `[첨부정정]`)와 지분공시·발행공시·기타공시는 뺀다.
  - EDGAR: 10-K·10-Q·20-F·40-F(전환기 양식 포함), Schedule 13D, 그리고 8-K 중 항목 1.01(중요 계약 체결)·1.02(해지)·1.03(파산·회생)·1.05(사이버 보안 사고)·2.01(인수·처분 완료)·2.02(실적)·2.04(채무 조기 상환 사유)·2.05(구조조정)·2.06(자산 손상)·3.01(상장 요건 미달)·3.03(주주 권리 변경)·4.01(감사인 변경)·4.02(과거 재무제표 신뢰 불가)·5.01(경영권 변동)·5.02(임원 변동)이 있는 것. 정정(`/A`), 6-K(외국 기업이 자주 낸다), Form 3·4·5·144, 13G, 그 밖의 8-K 항목(채무 발생, 주주총회 결과, Reg FD, 기타 사항 등)은 뺀다.
- **언제 받나**: 10분마다 저장된 공시 목록(`stock_disclosure_fetches`, 종목 화면·아침 요약과 같은 저장본)을 본다. 출처가 공시를 받는 시간(평일 DART 07:00~19:00 서울, EDGAR 06:00~22:00 뉴욕)에는 그 전에 목록을 새로 받는다. 미국 종목은 매번 EDGAR 제출 색인 하나를 다시 받는다. 국내 종목은 먼저 DART에 그 회사의 어제·오늘 공시를 한 번 묻고, 저장본에 없는 접수번호가 있을 때만 유형별 목록 전체를 다시 받는다(DART 하루 한도를 아끼려고). 그 시간 밖에는 새로 받지 않고, 종목 화면이나 아침 요약이 받은 저장본만 본다.
- **한 번만**: 공개된 지 24시간 안의 공시만 알린다(EDGAR는 접수 시각, DART는 날짜로 어제·오늘). 그래서 처음 켜거나 관심 종목을 더해도 지난 공시가 쏟아지지 않는다. 보낸 공시는 DB(`discord_filing_alerts`)에 남겨 다시 시작해도 되풀이하지 않는다.
- **메시지**: 한 번 볼 때 새로 찾은 공시를 모두 '중요 공시 N건' 메시지 하나에 담는다. 한 줄은 아침 요약의 새 공시와 같다(종목 이름, 날짜, 원문 링크 제목). 멘션은 막혀 있고 길면 "외 N건"으로 자른다.
- **실패**: 전송이 실패하면 `filing alerts not sent: …`(상태와 오류 번호만)를 남기고 아무것도 기록하지 않은 채 15분 쉰다. 성공하면 `filing alerts sent: 2`처럼 건수만 남긴다. 종목·제목은 로그에 남기지 않는다. 받기가 실패하면 공시 타임라인과 같은 로그(`stock disclosures dart: …`) 또는 `filing alerts: dart probe: …`가 남고 다음 확인 때 다시 한다.

## 소유자 체크리스트

모두 브라우저(디스코드)와 ser8에서 한다. 토큰은 채팅·커밋·스크린샷에 붙이지 않는다. 서버·채널·사용자 ID도 이 저장소에 적지 않는다.

### 필요 없는 것

슬래시 명령과 게이트웨이를 쓰지 않으므로 **애플리케이션 ID, 퍼블릭 키, 서버(guild) ID, Interactions Endpoint URL, Privileged Gateway Intents는 필요 없다.** 환경변수로 넣지 않는다. 애플리케이션 ID는 아래 2의 초대 주소를 만들 때 개발자 포털이 알아서 넣는다.

### 1. 봇 만들기 (브라우저)

1. <https://discord.com/developers/applications> → **New Application** → 이름(예: `stocks`) → **Create**.
2. **Installation** 탭 → **Install Link**를 **None**으로 → **Save Changes**. (다음 단계에서 Public Bot을 끄려면 먼저 이것을 꺼야 한다.)
3. **Bot** 탭:
   - **Public Bot** 끄기(다른 사람이 이 봇을 자기 서버에 넣지 못하게).
   - **Privileged Gateway Intents** 세 개는 모두 꺼진 그대로 둔다.
   - **Reset Token** → 나온 토큰을 복사한다. 이 화면에서 한 번만 보인다. 4에서 바로 넣는다.

확인: Bot 탭에 Public Bot이 꺼져 있고 Intents가 모두 꺼져 있다.

### 2. 봇을 서버에 초대하기 (브라우저)

1. 같은 애플리케이션의 **OAuth2** 탭 → **OAuth2 URL Generator**.
2. **Scopes**: `bot` 하나만.
3. **Bot Permissions**: **Send Messages**, **Embed Links** 두 개만(관리자 권한은 주지 않는다).
4. 아래에 생긴 주소를 복사해 브라우저로 연다 → 요약을 받을 서버 선택 → **승인**. 서버에 "서버 관리하기" 권한이 있는 계정이어야 한다.

주소는 이런 모양이다: `https://discord.com/oauth2/authorize?client_id=<애플리케이션 ID>&permissions=18432&integration_type=0&scope=bot`(18432 = Send Messages 2048 + Embed Links 16384). 손으로 만들 때는 General Information 탭의 Application ID를 `<애플리케이션 ID>` 자리에 넣는다.

채널이 비공개(일부 역할만 보는 채널)면 그 채널의 **설정 → 권한**에 봇(또는 봇 역할)을 더하고 **채널 보기**, **메시지 보내기**, **링크 첨부**를 허용한다. 공개 채널이면 따로 할 일이 없다.

확인: 서버 멤버 목록에 봇이 오프라인으로 보인다(게이트웨이에 붙지 않으므로 늘 오프라인이다).

### 3. 채널 ID 얻기 (디스코드 앱)

1. **사용자 설정 → 고급 → 개발자 모드** 켜기.
2. 요약을 받을 채널 이름을 오른쪽 클릭(모바일은 길게 누르기) → **채널 ID 복사**. 17~20자리 숫자다.

### 4. 환경변수 넣기 (ser8)

stocks는 `apps` 계정의 rootless Podman 컨테이너로 돈다(`container-cutover.md`). 환경 파일은 호스트의 `/home/apps/stocks/server.env`(600, apps 소유)이고, 유닛(`deploy/podman/stocks.container`)이 `EnvironmentFile=`로 읽는다. 저장소의 `deploy/server.env.example`은 고치지 않는다(값은 이 파일에만 둔다).

```sh
sudoedit /home/apps/stocks/server.env          # 소유자, sudo
```

파일 끝에 더한다:

```
STOCKS_DISCORD_BOT_TOKEN=<1의 토큰>
STOCKS_DISCORD_CHANNEL_ID=<3의 채널 ID>
# 선택. 서울 시각 HH:MM, 비우면 08:30
STOCKS_DISCORD_SUMMARY_TIME=
```

**따옴표 없이** 넣는다: podman의 env 파일은 따옴표를 벗기지 않아 `"…"`가 값에 들어간다(그러면 채널 ID가 숫자가 아니라서 꺼진다). 앞뒤 공백은 서버가 무시한다. 그다음 다시 시작하고 로그를 본다:

```sh
ssh apps@localhost systemctl --user restart stocks
ssh apps@localhost journalctl --user -u stocks -n 30 --no-pager | grep -i discord
```

아직 컨테이너로 옮기기 전(system 유닛 `stocks`)이면 파일은 `/home/stocks/stocks/server.env`, 다시 시작은 `sudo systemctl restart stocks`, 로그는 `sudo journalctl -u stocks`다. 옮길 때 `cutover.sh`가 이 줄들도 함께 옮긴다.

나가는 곳은 `discord.com`(공인 주소의 HTTPS) 하나다. apps의 egress 규칙은 사설 대역만 막으므로 바꾸지 않아도 된다 [추측: apps 계정에서 `discord.com`으로 연결해 보지는 않았다].

확인: `Discord morning summary at 08:30 (Seoul) on KRX trading days`, `Discord price and thesis alerts during the KRX and US regular sessions`, `Discord alerts of important watchlist filings from DART and EDGAR`. 대신 아래가 나오면 고친 뒤 다시 시작한다(값은 로그에 나오지 않는다).

| 로그 | 뜻 |
|---|---|
| `STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty` | 둘 다 비어 있다(꺼짐) |
| `STOCKS_DISCORD_… is empty` | 하나만 넣었다 |
| `STOCKS_DISCORD_CHANNEL_ID is not a channel ID` | 숫자 ID가 아니다(채널 이름이나 링크를 넣었다) |
| `STOCKS_DISCORD_SUMMARY_TIME is not HH:MM` | 시각 형식이 틀렸다(`08:30`처럼). 요약만 꺼지고 알림은 돈다 |
| `STOCKS_OWNER_EMAIL is empty` | 소유자가 없어 요약하고 알릴 것이 없다 |
| `TOSS_CLIENT_ID or TOSS_CLIENT_SECRET is empty: the Discord alerts are off` | 토스 시세가 없어 가격·가설 알림만 꺼진다. 요약과 중요 공시 알림은 돈다 |
| `DART_API_KEY is empty: Discord alerts of important watchlist filings from EDGAR only` | DART 키가 없어 국내 공시는 알리지 않는다. 미국 공시 알림은 돈다 |

### 5. 첫 요약 확인

다음 거래일 요약 시각이 지나면 채널에 메시지가 오고 로그에 `morning summary sent`가 남는다. 그 전에 보고 싶으면 거래일 낮에 `STOCKS_DISCORD_SUMMARY_TIME`을 몇 분 뒤로 넣고 다시 시작한다. 그날 하나가 가면 그날은 더 가지 않으므로, 확인한 뒤 줄을 비우고 다시 시작해도 기본 시각 요약은 다음 거래일부터 온다.

| 로그 | 뜻과 할 일 |
|---|---|
| `morning summary not sent: discord: status 401 (code 0)` | 토큰이 틀렸거나 재발급됐다. 1의 Reset Token으로 새 토큰을 넣는다 |
| `… status 403 (code 50001)` 또는 `(code 50013)` | 봇이 그 채널을 못 보거나 권한이 없다. 2의 권한·비공개 채널 설정을 본다 |
| `… status 404 (code 10003)` | 채널 ID가 틀렸다(다른 서버의 채널이거나 지워진 채널) |
| `… status 429` / `5xx` | 디스코드 쪽 문제. 세 번 해 보고 그날은 건너뛴다. 다음 날 다시 보낸다. 알림이면 15분 뒤 다시 본다 |

알림의 오류도 같은 뜻이다(`alerts not sent: …`, `filing alerts not sent: …`). 첫 알림을 보고 싶으면 정규장 중에 종목 탭 '가격 알림'에서 지금 가격에 아주 가까운 가격을 넣고 1~2분 기다린 뒤 지운다.

### 끄기와 토큰 바꾸기

- 끄기: 두 줄의 값을 비우고 4의 명령으로 다시 시작한다(요약과 알림이 함께 꺼진다). 봇을 서버에서 빼려면 서버 멤버 목록에서 봇을 추방한다. 가격·가설 알림만 끄려면 웹에서 가격 알림을 지우고 가설 근접 거리를 0으로 한다. 중요 공시 알림은 따로 끄는 설정이 없다(관심 종목에서 뺀 종목은 오지 않는다).
- 토큰 유출이 의심되면: 개발자 포털 Bot 탭 **Reset Token**(옛 토큰은 바로 무효) → 새 값을 `/home/apps/stocks/server.env`에 넣고 다시 시작한다.
