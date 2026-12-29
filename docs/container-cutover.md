# stocks를 컨테이너로 옮기기 (한 번만)

system 유닛 `stocks`(계정 `stocks`, `/home/stocks/stocks`, `deploy/stocks.service`)에서 `apps` 계정(uid 1008)의 rootless Podman 컨테이너(`deploy/podman/stocks.container`, 사용자 유닛 `stocks.service`)로 옮긴다. 방식은 harness 저장소의 `docs/containers.md`와 같고, study가 먼저 옮겼다(harness `docs/study-container-cutover.md`).

- 포트는 그대로 `127.0.0.1:8092`다. 옮길 때는 터널(`stocks.eno74.party` → `http://127.0.0.1:8092`)과 대시보드의 요약 카드(`GET /api/summary`, 토큰)를 바꾸지 않았다. 그 뒤 공개 주소와 Google 로그인을 없애고 tailnet으로만 열었다(아래 'tailnet'). 옮기기의 1–5단계와 되돌리기는 그 전의 기록이다.
- 키 전환(`owner-checklist.md` 9단계, `deploy/switch-over.sh`)이 끝난 뒤에 한다. `switch-over.sh`·`import-from-dashboard.sh`는 system 유닛의 배치(`/home/stocks/stocks`, `systemctl restart stocks`)를 가정하므로 옮긴 뒤에는 쓰지 않는다.
- 멈추는 시간은 옛 유닛을 멈춘 때부터 컨테이너가 답할 때까지다: 데이터 복사(DB 약 40MB와 일일 백업 5개)와 시작, 1분 안팎. 그동안 실시간 시세와 수집이 멈추므로 **KRX 정규장(평일 09:00–15:30 KST)에는 하지 않는다.** `cutover.sh`는 그 시간에 `--force` 없이는 멈춘다(공휴일은 모르므로 장이 열린 것으로 본다).
- 옛 디렉터리 `/home/stocks/stocks`는 옮기면서 바꾸지 않는다. 되돌리기가 그것을 쓴다.

## 무엇이 어디에

| 무엇 | 어디 | 메모 |
|---|---|---|
| 이미지 | `deploy/podman/Containerfile` | 다단계 빌드: 화면(`node:24-bookworm-slim`), 서버(`golang:1.27.4-bookworm`, `CGO_ENABLED=0`, dev 태그 없이, CI와 같은 dev 표식 검사). 실행 단계는 `gcr.io/distroless/static-debian12:nonroot`(CA 인증서와 tzdata, 셸 없음)에 `/app/stocks`와 `/app/web/dist`만. 빌드 컨텍스트는 저장소 루트이고 `.containerignore`가 비밀값·DB·빌드 산출물을 뺀다 |
| 유닛 | `deploy/podman/stocks.container` | Quadlet. `~apps/.config/containers/systemd/`에 두면 `daemon-reload` 때 사용자 유닛 `stocks.service`가 생긴다. `[Install] WantedBy=default.target`이라 apps의 사용자 관리자가 뜰 때(부팅, linger) 같이 뜬다 |
| 배포 | `deploy/podman/deploy.sh` | harness의 `deploy/podman/deploy.sh`를 이 서비스 하나로 줄인 것. 아래 '이후 배포' |
| 옮기기 | `deploy/podman/cutover.sh` | 이 문서의 1–5단계를 한 번에. 실패하면 옛 유닛으로 되돌린다 |
| 호스트 파일 | `/home/apps/stocks/` | `server.env`(600), `data/`(700, `stocks.db`, `backups/`), `run/`(700, tailscale serve가 붙는 소켓). 모두 apps 소유 |
| 로그 | `ssh apps@localhost journalctl --user -u stocks` | 컨테이너 출력은 journald로 간다 |

유닛이 옛 system 유닛에서 이어받은 것: 루프백 포트 하나(`PublishPort=127.0.0.1:8092:8092`, 안에서는 `0.0.0.0:8092`), 쓸 수 있는 곳은 `data/` 하나(`ReadOnly=true`, `/tmp`·`/run`은 podman의 tmpfs), 권한 없음(`DropCapability=ALL`, `NoNewPrivileges=true`), 한도(`PidsLimit=128`, `--memory=2g`, `--memory-swap=2560m`(스왑 512M), `memory.high` 1536M, `cpu.weight` 50: `TasksMax`·`MemoryMax`·`MemorySwapMax`·`MemoryHigh`·`CPUWeight`와 같은 값), `--umask=0077`, `Restart=on-failure`. `Network=pasta`라서 호스트의 루프백에서 온 연결은 컨테이너 안에서도 `127.0.0.1`에서 온 것으로 보인다. 그래서 연결한 프로세스가 누구인지 알 수 없고, 화면은 이 포트가 아니라 소켓에서 답한다(아래 'tailnet'). `UserNS=keep-id:uid=65532,gid=65532`로 호스트의 apps가 안의 65532이므로 `data/`의 파일은 호스트에서 apps 소유다. `TZ=Asia/Seoul`: 옛 유닛은 호스트의 시간대로 돌았고, 일일 백업의 파일 이름과 로그 시각이 지역 시간이다.

환경: `server.env`에는 비밀값과 계정, 그리고 tailnet 주소(`STOCKS_PUBLIC_URL`, 공개 저장소에 tailnet 이름을 적지 않으려고)를 둔다. 비밀이 아닌 경로 설정(`STOCKS_TAILNET_SOCKET`, `STOCKS_ADDR`, `STOCKS_DB`, `STOCKS_BACKUP_DIR`, `STOCKS_WEB_DIR`, `TZ`)은 유닛의 `Environment=`에 컨테이너 안의 값으로 있다. podman은 `--env`를 `--env-file`보다 우선하므로 `server.env`에 같은 이름이 남아 있어도 유닛의 값이 이긴다(옛 유닛에서는 반대로 `server.env`가 이겼다). **podman의 env 파일은 따옴표를 벗기지 않는다**: `KEY="x"`면 값이 `"x"`다.

## egress

옛 유닛은 `IPAddressDeny=`로 사설·CGNAT·링크 로컬 대역을 막았다. 컨테이너에서는 harness의 `apps-egress` 규칙(nftables, uid 1008이 사설 대역으로 여는 새 연결을 버림)이 그 일을 한다. 이미 study 때 설치되어 있고 `cutover.sh`는 `apps-egress.service`가 active인지 본다.

stocks가 나가는 곳은 모두 공인 주소의 HTTPS다: 디스코드(`discord.com`), 토스증권(`openapi.tossinvest.com`, 실시간 `openapi-ws.tossinvest.com`), 한국투자증권(`openapi.koreainvestment.com:9443`), OpenDART(`opendart.fss.or.kr`, `dart.fss.or.kr`), 공공데이터포털(`apis.data.go.kr`), Alpha Vantage, SEC(`www.sec.gov`, `data.sec.gov`), FINRA(`cdn.finra.org`), FRED(`api.stlouisfed.org`), ECOS(`ecos.bok.or.kr`), 야후 파이낸스(`query1.finance.yahoo.com`, #20에서 더함). LAN·tailnet·호스트의 루프백에 있는 것을 부르지 않는다(대시보드가 stocks를 부르고, stocks는 대시보드를 부르지 않는다). 그래서 **규칙은 바꾸지 않아도 된다.** 2026-12-03 apps 계정에서 야후를 뺀 위 주소 전부에 TCP 연결이 열리는 것을 확인했다(야후는 그 뒤에 더해 apps 계정에서는 확인하지 않았다. 닿지 않으면 야후 수집만 한 번 로그를 남기고 건너뛴다). 토스의 허용 IP는 ser8의 공인 IP 그대로다(pasta는 호스트의 소켓으로 나간다).

## 한 번에: `deploy/podman/cutover.sh` (eno74)

```sh
git switch main && git pull
deploy/podman/cutover.sh --dry-run    # 검사와 계획만. sudo 암호를 묻는다(옛 server.env와 data/는 root만 본다)
deploy/podman/cutover.sh              # 옮기기
deploy/podman/cutover.sh --rollback   # 옛 유닛으로, 컨테이너의 데이터를 가지고
```

eno74로 실행한다(`sudo`로 실행하지 않는다: apps로 들어가는 ssh 키가 eno74의 것이다). root가 필요한 곳에서 sudo가 암호를 묻는다. 빌드가 sudo의 유효 시간보다 길면 4단계에서 다시 묻는다.

1. 검사(바꾸는 것 없음): root가 아님, `apps-egress.service` active, `ssh apps@localhost`, 옛 유닛 active이고 `/`가 200, 컨테이너 유닛은 inactive(이미 옮겼으면 "already cut over"로 끝난다), 옛 `server.env`와 `data/stocks.db`가 있음, 장 시간.
2. apps 홈: `/home/apps/stocks`와 `data/`(700, apps), `server.env`(600, apps). 옛 `server.env`를 root 셸이 읽어 새 파일을 쓴다: 유닛이 정하는 이름(`STOCKS_ADDR`, `STOCKS_DB`, `STOCKS_BACKUP_DIR`, `STOCKS_WEB_DIR`, `STOCKS_PUBLIC_URL`)은 빼고, 값은 systemd가 읽는 그대로 옮긴다(앞뒤 공백, 값을 감싼 `"…"`·`'…'`, 큰따옴표 안의 `\"`·`\\`·`` \` ``·`\$` 이스케이프를 벗긴다). 출력은 이름뿐이다(옮긴 이름, 따옴표를 벗긴 이름, 뺀 이름, 요약 토큰이 있는지). `NAME=VALUE`가 아닌 줄이나 값 중간의 따옴표가 있으면 줄 번호·이름을 대고 아무것도 쓰지 않고 멈춘다. `GOOGLE_CLIENT_ID`·`GOOGLE_CLIENT_SECRET`이 비었으면 멈춘다(배포 빌드는 그것 없이 시작하지 않는다).
3. 이미지와 유닛: `deploy/podman/deploy.sh --install-only`. 빌드(guard 아래)와 apps로 옮기기, Quadlet 설치. 옛 유닛은 계속 답한다. 실패하면 여기서 끝나고 옛 유닛은 그대로다.
4. 옛 유닛 끄기: `sudo systemctl disable --now stocks`, 포트가 비었는지 확인, 그다음 `sudo rsync -a --delete /home/stocks/stocks/data/ /home/apps/stocks/data/`, `chown -R apps`, `stocks.db`를 `cmp`로 비교. 멈춘 뒤에 복사하므로 SQLite 파일(`stocks.db`, `-wal`, `-shm`)이 한 시점의 것이다.
5. 컨테이너 켜기: apps로 `systemctl --user start stocks`. 60초 안에 유닛이 active이고 `http://127.0.0.1:8092/`가 200, `/api/auth/me`가 401(세션 없이 서버가 직접 답함), 3초 뒤에도 active. 요약 토큰이 있으면 그 토큰으로 `GET /api/summary`가 200(대시보드 카드가 하는 호출. 토큰은 파이프로 `curl -H @-`에 간다). 마지막으로 `https://stocks.eno74.party/api/auth/me`가 401인지(경고만).

4나 5에서 실패하면(Ctrl-C 포함) 자동으로 되돌린다: 컨테이너 로그 마지막 30줄을 보여 주고, 컨테이너를 멈추고 Quadlet 파일을 지우고 `daemon-reload`, 옛 유닛을 `enable --now`하고 같은 확인(`/` 200, `/api/auth/me` 401)을 한다. 옛 유닛은 옮기기 전 그대로인 자기 `data/`로 다시 뜬다. 스크립트는 실패로 끝난다. apps 홈의 사본(`server.env`, `data/`)과 이미지는 남고, 다시 돌리면 덮어쓴다.

끝나면 브라우저에서 `https://stocks.eno74.party`: Google 로그인 → 관심 종목과 차트가 그대로인지 → 장중이면 실시간 표시 → 대시보드의 주식 카드.

테스트(`cmd/server/cutover_script_test.go`)는 `CUTOVER_*`와 `DEPLOY_TARGET=local`로 경로·`sudo`·`systemctl`·`deploy.sh`·주소·시각을 임시 디렉터리의 가짜로 바꿔 root 없이 돌린다: 옮기기와 다시 돌리기, `--rollback`(응답하지 않는 컨테이너에서도), 컨테이너가 답하지 않을 때의 자동 되돌리기, 빌드 실패(옛 유닛을 건드리지 않음), 읽을 수 없는 `server.env` 줄, 장 시간(09:00·15:29는 열림, 15:30은 닫힘)과 `--force`, `--dry-run`. 모든 실행에서 두 `server.env`의 값이 출력에 없는지 본다.

## 손으로 하는 순서

스크립트를 쓸 수 없을 때의 같은 순서다. `sudo`가 필요한 단계는 소유자가 한다(**소유자**). 나머지는 eno74가 저장소 루트에서 한다(**eno74**). 3단계부터 5단계까지는 이어서 한다: 3단계 뒤 ser8이 다시 부팅되면 두 유닛이 같은 포트를 두고 다툰다.

### 1. 미리 보기 (eno74)

```sh
git switch main && git pull
systemctl is-active apps-egress.service stocks.service     # active, active
deploy/podman/deploy.sh --dry-run
```

`stocks.service is still active`와 `missing /home/apps/stocks/...`가 보이면 정상이다(아직 옮기기 전).

### 2. apps 홈 준비 (소유자)

비밀값은 화면에 나오지 않는다. 아래 명령이 보여 주는 것은 변수 이름뿐이다.

```sh
sudo install -d -m 700 -o apps -g apps /home/apps/stocks /home/apps/stocks/data
sudo install -m 600 -o apps -g apps /dev/null /home/apps/stocks/server.env
sudo sh -c "grep -vE '^[[:space:]]*(STOCKS_ADDR|STOCKS_DB|STOCKS_BACKUP_DIR|STOCKS_WEB_DIR|STOCKS_PUBLIC_URL)[[:space:]]*=' /home/stocks/stocks/server.env > /home/apps/stocks/server.env"

# podman은 따옴표를 벗기지 않는다. 이름이 나오면 그 줄의 따옴표(와 큰따옴표 안의 \ 이스케이프)를 지운다
sudo grep -E '^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*[[:space:]]*=[[:space:]]*["'\'']' /home/apps/stocks/server.env | cut -d= -f1
sudoedit /home/apps/stocks/server.env
# 남은 이름 확인(값은 나오지 않는다): GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET, STOCKS_OWNER_EMAIL, STOCKS_SUMMARY_TOKEN, 제공자 키
sudo grep -oE '^[A-Za-z_][A-Za-z0-9_]*=' /home/apps/stocks/server.env
sudo ls -la /home/apps/stocks
```

### 3. 이미지와 유닛 설치, 시작은 하지 않음 (eno74)

```sh
deploy/podman/deploy.sh --install-only
```

빌드에 몇 분 걸린다.

### 4. 옛 유닛 멈추고 데이터 복사 (소유자)

```sh
sudo systemctl disable --now stocks
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/          # 000 (아무도 듣지 않음)
sudo rsync -a --delete /home/stocks/stocks/data/ /home/apps/stocks/data/
sudo chown -R apps:apps /home/apps/stocks/data
sudo chmod 700 /home/apps/stocks/data
sudo cmp /home/stocks/stocks/data/stocks.db /home/apps/stocks/data/stocks.db && echo same
```

### 5. 시작과 확인 (eno74, 토큰 확인만 sudo)

```sh
ssh apps@localhost systemctl --user start stocks
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/                 # 200
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/api/auth/me      # 401
ssh apps@localhost systemctl --user is-active stocks                            # active
ssh apps@localhost journalctl --user -u stocks -n 20 --no-pager                 # listening on [::]:8092
# 요약 토큰 (값이 화면·명령 기록·프로세스 목록에 남지 않는다)
sudo sed -n 's/^STOCKS_SUMMARY_TOKEN=/Authorization: Bearer /p' /home/apps/stocks/server.env \
  | curl -s -o /dev/null -w '%{http_code}\n' -H @- http://127.0.0.1:8092/api/summary   # 200
curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/auth/me # 401
```

브라우저 확인은 위 '한 번에'의 끝과 같다.

## 되돌리기

옮긴 뒤에 옛 유닛으로 돌아갈 때(eno74): `deploy/podman/cutover.sh --rollback`. 장 시간 검사는 같다(`--force`). 컨테이너를 멈추고(이미 실패해 멈춰 있어도 된다), 옛 `data/`를 `data.before-rollback-<날짜-시각>`으로 옮기고, 컨테이너의 `data/`를 그 자리에 복사해 stocks 소유로 바꾼 뒤 옛 유닛을 `enable --now`하고 확인한다. 옛 유닛이 답하면 Quadlet 파일을 지우고 `daemon-reload`, 답하지 않으면 옛 유닛을 다시 끄고 컨테이너를 다시 켠다.

손으로(컨테이너에서 바뀐 데이터를 살리지 않을 때는 둘째 블록을 건너뛴다. 옛 디렉터리는 옮기기 직전 상태다):

```sh
# eno74
ssh apps@localhost 'systemctl --user stop stocks && rm ~/.config/containers/systemd/stocks.container && systemctl --user daemon-reload'
# 소유자: 컨테이너의 데이터를 가지고 갈 때만
sudo mv /home/stocks/stocks/data /home/stocks/stocks/data.before-rollback
sudo rsync -a /home/apps/stocks/data/ /home/stocks/stocks/data/
sudo chown -R stocks:stocks /home/stocks/stocks/data && sudo chmod 700 /home/stocks/stocks/data
# 소유자
sudo systemctl enable --now stocks
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/api/auth/me      # 401
```

이미지만 직전 것으로 되돌릴 때(옮긴 뒤의 배포가 잘못됐을 때)는 `deploy/podman/deploy.sh --rollback`.

## 이후 배포 (eno74)

```sh
deploy/podman/deploy.sh --dry-run        # 할 일만 보여 준다. 읽기만 하는 검사는 실제로 한다
deploy/podman/deploy.sh                  # 빌드 → apps로 옮김 → 유닛 설치 → 재시작 → 상태 확인
deploy/podman/deploy.sh --rollback       # 직전 이미지(:previous)로 되돌리고 재시작
```

1. 검사: 옛 system 유닛이 active면 멈춘다(`--install-only`는 된다). `/home/apps/stocks/server.env`와 `data/`가 없으면 멈춘다. 커밋하지 않은 변경이 있으면 멈춘다(`--allow-dirty`로 넘기면 태그에 `-dirty`가 붙는다).
2. `podman build`(guard 아래: 30분, 6GB, 300 프로세스)로 `localhost/stocks:<커밋>`을 만든다. 테스트·린트는 돌리지 않는다: CI(`Verify`)를 통과한 main에서 배포한다.
3. `podman save | ssh apps@localhost podman load`. apps 쪽에서 `:current`를 `:previous`로, 새 이미지를 `:current`로 하고 그 밖의 `localhost/stocks` 버전은 지운다. 빌드한 쪽의 태그도 지운다(빌드 캐시는 남는다).
4. Quadlet 파일을 `~apps/.config/containers/systemd/`에 넣고 `daemon-reload`, 유닛이 생겼는지 확인.
5. `systemctl --user restart stocks`, `http://127.0.0.1:8092/api/summary`가 HTTP로 답하고(토큰이 없으니 401) tailnet 소켓(`~apps/stocks/run/stocks.sock`)이 생길 때까지 60초 기다린다. 안 되면 유닛의 마지막 로그를 보여 주고 실패로 끝난다. 되돌리기는 `--rollback`.

4단계는 소켓 디렉터리 `~apps/stocks/run`(700)도 만든다.

`scripts/deploy.sh`는 system 유닛에 배포하는 옛 방식이다. 옮긴 뒤에는 옛 유닛이 active가 아니므로 멈춘다.

시험(옮기기 전에 해 본 것): `DEPLOY_TARGET=local`과 `DEPLOY_QUADLET`·`DEPLOY_IMAGE`·`DEPLOY_HEALTH_URL`·`DEPLOY_SOCKET`·`DEPLOY_REQUIRED`·`DEPLOY_REPLACES=`로 이름·포트·디렉터리를 바꾼 유닛을 eno74의 사용자 관리자에서 다른 루프백 포트로 돌릴 수 있다. 끝나면 유닛 파일, 이미지(`localhost/<이름>:*`와 빌드 캐시), 디렉터리를 지운다.

## tailnet

2026-12-21부터 stocks는 소유자의 tailnet 안에서만 열리고 로그인이 없다(이유와 검사는 `design.md` 4절). 대시보드(dashboard#135)와 같은 방식이다.

| 무엇 | 값 |
|---|---|
| 주소 | `https://ser8.<tailnet>.ts.net:10000`(`server.env`의 `STOCKS_PUBLIC_URL`). 443은 대시보드, 8443은 vaultwarden |
| tailscale serve | `sudo tailscale serve --bg --https=10000 unix:/home/apps/stocks/run/stocks.sock`(root 또는 tailscale operator, 한 번. 설정은 tailscaled가 기억한다). `tailscale serve status`에 `https://ser8.<tailnet>.ts.net:10000 (tailnet only)`와 `|-- / proxy unix:/home/apps/stocks/run/stocks.sock`가 보인다 |
| 소켓 | 호스트 `/home/apps/stocks/run/stocks.sock`(디렉터리 700 apps, 소켓 600) = 컨테이너 `/run/stocks/stocks.sock`(`STOCKS_TAILNET_SOCKET`). 같은 디렉터리의 `split.sock`(`STOCKS_SPLIT_SOCKET`)은 `split` 명령만 쓴다(`tailscale serve`에 걸지 않는다). 서버가 뜰 때 만들고 남은 것은 지운다 |
| 허용 로그인 | `server.env`의 `STOCKS_TAILNET_LOGIN`(소유자 tailnet 계정 하나). 값은 커밋하지 않는다. 비면 서버가 뜨지 않는다 |
| 루프백 포트 | `127.0.0.1:8092`는 `GET /api/summary`(대시보드 요약 카드, 토큰)만 답한다. 다른 경로는 404이고 `Tailscale-User-Login`을 보내도 화면이 열리지 않는다. 요약 경로는 tailnet 주소에서도 토큰으로 답한다 |
| 대시보드 | 대시보드의 링크와 요약 카드는 `DASHBOARD_STOCKS_URL`(비우면 `https://stocks.eno74.party`) 하나를 쓴다. 공개 주소에서는 요약과 화면이 더 답하지 않으므로 대시보드 `server.env`의 그 값을 `https://ser8.<tailnet>.ts.net:10000`으로 바꾸고 대시보드를 재시작한다(대시보드 쪽 작업, 소유자). 요약 경로는 tailnet 주소에서 토큰으로 답한다 |
| 공개 주소 | `https://stocks.eno74.party/api/discord/interactions` 하나(디스코드 명령, 서명 검사). 대시보드 터널의 공개 호스트 이름 `stocks.eno74.party` → `http://127.0.0.1:8092`와 DNS 레코드는 남기고, 터널 경로를 `/api/discord/interactions`로 좁힌다(Cloudflare 대시보드, 소유자, `owner-checklist.md` 15). 좁히기 전에도 서버는 터널이 넘긴 요청(`CF-Connecting-IP`·`CF-Ray`)에 그 경로 말고는 404로 답한다 |
| 디스코드 명령 | 디스코드가 공개 경로로 보낸다(`trading.md` 6절 '디스코드 명령'). Interactions Endpoint URL은 그대로 `https://stocks.eno74.party/api/discord/interactions` |

확인(eno74, 배포 뒤):

```sh
tailscale serve status                                                          # :10000 → unix:/home/apps/stocks/run/stocks.sock
curl -s -o /dev/null -w '%{http_code}\n' https://ser8.<tailnet>.ts.net:10000/   # 200 (소유자 tailnet 계정의 기기에서), 다른 계정이면 403
curl -s -o /dev/null -w '%{http_code}\n' -H 'Tailscale-User-Login: x' http://127.0.0.1:8092/   # 404 (루프백 포트는 화면을 답하지 않는다)
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/api/summary      # 401 (토큰 없음)
curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/                       # 404 (화면은 공개 주소에 없다)
curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/summary            # 404 (요약도 공개가 아니다)
curl -s -o /dev/null -w '%{http_code}\n' -X POST https://stocks.eno74.party/api/discord/interactions   # 401 (서명 없음)
ssh apps@localhost journalctl --user -u stocks -n 30 --no-pager | grep -E 'listening|Discord commands'
```

## 정리 (소유자, 컨테이너로 며칠 문제없이 돈 뒤)

되돌릴 일이 없다고 판단한 뒤에만 한다. 이 뒤로는 `cutover.sh --rollback`을 쓸 수 없다.

```sh
# 1. 옛 디렉터리 전체를 /root에 묶어 둔다(server.env와 tunnel.env의 비밀값이 들어 있다: root만 읽는다)
sudo tar -C /home/stocks -czf /root/stocks-system-unit-$(date +%Y%m%d).tar.gz stocks
sudo chmod 600 /root/stocks-system-unit-*.tar.gz
sudo tar -tzf /root/stocks-system-unit-*.tar.gz | grep -c .        # 파일 수가 나오면 된다

# 2. 옛 유닛과 sudoers (deploy/install-ser8.sh --undo 와 같다)
sudo systemctl disable --now stocks stocks-tunnel 2>/dev/null || true
sudo rm -f /etc/systemd/system/stocks.service /etc/systemd/system/stocks-tunnel.service /etc/sudoers.d/stocks
sudo systemctl daemon-reload

# 3. 옛 디렉터리
sudo rm -rf /home/stocks/stocks
# 계정까지 지울 때(홈과 ssh 키가 지워진다)
sudo userdel -r stocks
```

묶음은 필요 없어진 뒤 `sudo rm /root/stocks-system-unit-*.tar.gz`. 저장소의 옛 배포 파일(`deploy/stocks.service`(터널 유닛 `deploy/stocks-tunnel.service`는 tailnet으로 바꿀 때 지웠다), `deploy/install-ser8.sh`, `scripts/deploy.sh`, `scripts/deploy-remote.sh`, `deploy/switch-over.sh`, `deploy/import-from-dashboard.sh`)은 이 정리 뒤에 지운다. 그 전에는 되돌리기가 쓴다.
