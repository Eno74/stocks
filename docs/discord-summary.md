# 디스코드 아침 요약

한국 장이 열리는 날(KRX 거래일) 아침에 소유자의 디스코드 채널 하나로 요약 메시지 한 개를 보낸다. 서버 프로세스 안에서 돌고(새 서비스·크론 없음) 디스코드 REST API(`POST /channels/{id}/messages`, 봇 토큰)로 보내기만 한다. 게이트웨이 상시 접속과 슬래시 명령은 없다. 코드는 `internal/stocks/morning_summary.go`(내용·일정·전송 기록), `internal/stocks/krx_calendar.go`(휴장일), `internal/discord`(전송), 연결은 `cmd/server/morning.go`.

## 하는 일

- **언제**: 서울 시각 `STOCKS_DISCORD_SUMMARY_TIME`(기본 `08:30`)부터 한 시간 안에, KRX 거래일에 한 번. 주말과 KRX 휴장일(공휴일·대체공휴일·근로자의 날·선거일·연말 휴장)에는 보내지 않는다. 서버가 그 한 시간 동안 내내 꺼져 있었으면 그날은 건너뛴다.
- **한 번만**: 보낸 날의 서울 날짜를 DB(`discord_summaries`)에 남긴다. 서버를 다시 시작해도 같은 날 두 번 가지 않는다. 보낸 뒤 기록 전에 서버가 죽으면 그날 한 번 더 갈 수 있다(기록이 보낸 다음이라서).
- **실패**: 디스코드가 429면 기다리라는 만큼(30초까지), 5xx나 연결 실패면 2초·4초 뒤 다시 보내 모두 세 번까지 해 본다. 그래도 안 되거나 다른 4xx면 로그 한 줄(`morning summary not sent: discord: status 403 (code 50013)`처럼 상태와 디스코드 오류 번호만)을 남기고 그 프로세스는 그날 다시 보내지 않는다. 서비스는 그대로 돈다. 토큰·채널 ID·메시지 내용·종목은 로그에 남기지 않는다.
- **내용**(이미 있는 자료만):
  - 관심 종목(최대 20개, 관심 종목 순서): 이름, 가격, 전일 대비 등락률, 등급. 대시보드 요약 카드와 같은 `GET /api/summary`의 내용(`design.md` 7절)이다. 토스 키가 있으면 토스 시세, 없으면 저장된 마지막 종가. 시장 날씨와 가격 기준 시각을 같이 적는다.
  - 새 공시: 관심 종목의 공시 중 지난 요약을 보낸 뒤 나온 것(첫 요약은 전 거래일 요약 시각부터, 길어도 7일). 국내(DART)는 날짜만 있어 오늘 날짜의 공시는 다음 요약에 나온다. 저장본이 1시간보다 오래된 종목은 보내기 전에 다시 받는다(모두 합쳐 3분까지). 추정한 실적 발표일은 공시가 아니라 넣지 않는다.
  - 가설 판정: 달성·기한 만료로 판정된 가설 중 아직 알리지 않은 것(`discord_summary_theses`). 첫 요약 전에 이미 판정된 오래된 가설은 알린 것으로 치고 보여 주지 않는다.
  - 관심 종목이 없으면 "관심 종목이 없습니다."만 보낸다. 새 공시·판정이 없으면 그 부분을 뺀다. 길면 디스코드 한도(embed 4096자, 메시지 6000자) 안에서 자르고 "외 N건"을 붙인다. 멘션은 막혀 있다(누구도 호출하지 않는다).
- **휴장일 표**: `internal/stocks/krx_calendar.go`에 해마다의 KRX 휴장일을 적어 둔다(지금 2026·2027년). 표에 없는 해는 평일을 모두 거래일로 보고 로그에 한 줄 남긴다(`no KRX holiday list for 2028 …`). KRX가 12월에 다음 해 휴장일을 내면, 또는 임시공휴일이 생기면 한 줄 더한다.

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

확인: `Discord morning summary at 08:30 (Seoul) on KRX trading days`. 대신 아래가 나오면 고친 뒤 다시 시작한다(값은 로그에 나오지 않는다).

| 로그 | 뜻 |
|---|---|
| `STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty` | 둘 다 비어 있다(꺼짐) |
| `STOCKS_DISCORD_… is empty` | 하나만 넣었다 |
| `STOCKS_DISCORD_CHANNEL_ID is not a channel ID` | 숫자 ID가 아니다(채널 이름이나 링크를 넣었다) |
| `STOCKS_DISCORD_SUMMARY_TIME is not HH:MM` | 시각 형식이 틀렸다(`08:30`처럼) |
| `STOCKS_OWNER_EMAIL is empty` | 소유자가 없어 요약할 것이 없다 |

### 5. 첫 요약 확인

다음 거래일 요약 시각이 지나면 채널에 메시지가 오고 로그에 `morning summary sent`가 남는다. 그 전에 보고 싶으면 거래일 낮에 `STOCKS_DISCORD_SUMMARY_TIME`을 몇 분 뒤로 넣고 다시 시작한다. 그날 하나가 가면 그날은 더 가지 않으므로, 확인한 뒤 줄을 비우고 다시 시작해도 기본 시각 요약은 다음 거래일부터 온다.

| 로그 | 뜻과 할 일 |
|---|---|
| `morning summary not sent: discord: status 401 (code 0)` | 토큰이 틀렸거나 재발급됐다. 1의 Reset Token으로 새 토큰을 넣는다 |
| `… status 403 (code 50001)` 또는 `(code 50013)` | 봇이 그 채널을 못 보거나 권한이 없다. 2의 권한·비공개 채널 설정을 본다 |
| `… status 404 (code 10003)` | 채널 ID가 틀렸다(다른 서버의 채널이거나 지워진 채널) |
| `… status 429` / `5xx` | 디스코드 쪽 문제. 세 번 해 보고 그날은 건너뛴다. 다음 날 다시 보낸다 |

### 끄기와 토큰 바꾸기

- 끄기: 두 줄의 값을 비우고 4의 명령으로 다시 시작한다. 봇을 서버에서 빼려면 서버 멤버 목록에서 봇을 추방한다.
- 토큰 유출이 의심되면: 개발자 포털 Bot 탭 **Reset Token**(옛 토큰은 바로 무효) → 새 값을 `/home/apps/stocks/server.env`에 넣고 다시 시작한다.
