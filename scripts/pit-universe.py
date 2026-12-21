#!/usr/bin/env python3
"""Build the point-in-time universe file of the strategies' backtest (docs/trading.md 11 '시점별 종목 범위').

The file names, for each market, the stocks of the grade universe as of each month end (members from
the next trading day on), the daily bars of the members the database copy has no candles of, and the
delistings. The backtest reads it with -universe. Everything it holds comes from market data: keep it
and the cache outside the repository.

    python3 scripts/pit-universe.py --db <stocks.db copy> --cache <dir> --out <file.json.gz>

Keys come from the environment, the server's names (deploy/server.env.example), and are never printed:
KRX_OPENAPI_KEY, DATA_GO_KR_API_KEY, TIINGO_API_KEY. A source without its key is skipped with a warning.

Sources (terms checked 2026-12-21, docs/trading.md 11):
- KR members and bars: KRX Open API (KRX_OPENAPI_KEY; 유가증권·코스닥 일별매매정보, one call a market a
  day, 2010 on) or, without it, the public data portal's 금융위원회_주식시세정보 (DATA_GO_KR_API_KEY;
  getStockPriceInfo_V2, one call a month end and one a stock for its history). Each month end, the KOSPI
  and KOSDAQ common stocks (no preferred shares, SPACs, REITs or foreign issuers) ranked by market
  value; the first --kr-top are members. Without either key there is no KR part.
- US members: the English Wikipedia article 'S&P 100' as its newest revision at each month end showed
  it (CC BY-SA 4.0, the Wikimedia API). Old tickers map to today's (aliases), one share class a company.
- US bars: Tiingo's daily prices (TIINGO_API_KEY, adjusted for splits only here). Without it the
  members the database lacks stay without bars.
"""

import argparse
import datetime as dt
import gzip
import json
import os
import re
import sqlite3
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

# Wikimedia asks for a contact in the User-Agent: the repository's address.
UA = "stocks-backtest-universe/1 (https://github.com/Eno74/stocks; personal research)"
KR_API = "https://apis.data.go.kr/1160100/service/GetStockSecuritiesInfoService_V2/getStockPriceInfo_V2"
WIKI_API = "https://en.wikipedia.org/w/api.php"
TIINGO_API = "https://api.tiingo.com/tiingo/daily/"

# Old S&P 100 tickers by the ticker the store and Tiingo know the company by today.
US_ALIASES = {"FB": "META", "PCLN": "BKNG", "UTX": "RTX", "DWDP": "DD", "BK": "BNY"}
# Second share classes of a company already listed (the store keeps GOOGL and FOXA).
US_SECOND_CLASSES = {"GOOG", "FOX"}
# Tickers another company took over: bars before the date belong to the earlier company and are not used
# (FOXA: 21st Century Fox until Fox Corp listed; DOW: Dow Chemical until Dow Inc listed; DD: E. I. du
# Pont until DowDuPont, which kept the ticker as DuPont de Nemours).
US_BARS_FROM = {"FOXA": "2099-01-01", "DOW": "2019-03-20", "DD": "2017-09-01"}


def log(*args):
    print(*args, file=sys.stderr, flush=True)


def env_key(name, what):
    """The key in the environment variable name, or "" with a warning that what is skipped."""
    key = os.environ.get(name, "").strip()
    if not key:
        log(f"warning: {name} is empty: {what} skipped")
    return key


def fetch(url, headers=None, tries=4, gap=1.0):
    """GET url as JSON, retrying transient failures; the URL (it may carry a key) is never logged."""
    req = urllib.request.Request(url, headers={"User-Agent": UA, **(headers or {})})
    for attempt in range(tries):
        try:
            with urllib.request.urlopen(req, timeout=90) as r:
                body = r.read()
            time.sleep(gap)
            return json.loads(body)
        except urllib.error.HTTPError as e:
            if e.code == 404:
                time.sleep(gap)
                return None
            log(f"  http {e.code}, try {attempt + 1}")
            if e.code == 429:
                time.sleep(int(e.headers.get("Retry-After") or 60))
        except (urllib.error.URLError, TimeoutError, json.JSONDecodeError) as e:
            log(f"  {type(e).__name__}, try {attempt + 1}")
        time.sleep(5 * (attempt + 1))
    raise SystemExit("a request kept failing")


def cached(cache, name, make):
    path = os.path.join(cache, name + ".json.gz")
    if os.path.exists(path):
        with gzip.open(path, "rt") as f:
            return json.load(f)
    value = make()
    tmp = path + ".tmp"
    with gzip.open(tmp, "wt") as f:
        json.dump(value, f)
    os.replace(tmp, path)
    return value


def trading_days(db, index):
    return [r[0] for r in db.execute(
        "SELECT date FROM stock_daily_candles WHERE kind = 'index' AND symbol = ? ORDER BY date", (index,))]


def month_ends(days, first):
    ends = {}
    for d in days:
        if d >= first:
            ends[d[:7]] = d
    return [ends[m] for m in sorted(ends)]


def next_day(days, date):
    for d in days:
        if d > date:
            return d
    return ""


def spans_of(snapshots, days):
    """Members by symbol as [from, to) spans: the set of each month end is the membership from the next
    trading day until the next set takes over."""
    def after(date):
        return next_day(days, date) or (dt.date.fromisoformat(date) + dt.timedelta(days=1)).isoformat()

    out = {}
    dates = sorted(snapshots)
    for i, date in enumerate(dates):
        start = after(date)
        end = after(dates[i + 1]) if i + 1 < len(dates) else ""
        for symbol in snapshots[date]:
            spans = out.setdefault(symbol, [])
            if spans and spans[-1]["to"] == start:
                spans[-1]["to"] = end
            else:
                spans.append({"from": start, "to": end})
    return out


def stored_symbols(db):
    return {r[0] for r in db.execute("SELECT DISTINCT symbol FROM stock_daily_candles WHERE kind = 'stock'")}


# --- KR: the public data portal ---------------------------------------------------------------------

def kr_rows(key, params):
    rows, page = [], 1
    while True:
        q = {"serviceKey": key, "resultType": "json", "numOfRows": 5000, "pageNo": page, **params}
        got = fetch(KR_API + "?" + urllib.parse.urlencode(q))
        header = (got or {}).get("response", {}).get("header", {})
        if header.get("resultCode") != "00":
            raise SystemExit(f"public data portal: result {header.get('resultCode')} {header.get('resultMsg')}")
        body = got["response"]["body"]
        items = body.get("items") or {}
        batch = items.get("item") or [] if isinstance(items, dict) else []
        if isinstance(batch, dict):
            batch = [batch]
        rows += [{k: r.get(k) for k in ("basDt", "srtnCd", "itmsNm", "mrktCtg", "mkp", "clpr", "trqu", "lstgStCnt", "mrktTotAmt")}
                 for r in batch]
        if page * 5000 >= int(body.get("totalCount") or 0):
            return rows
        page += 1


def kr_common(row):
    """A KOSPI or KOSDAQ common stock of a domestic issuer: no preferred share (a code not ending in 0),
    SPAC, REIT or foreign issuer (codes from 9)."""
    code, name = row["srtnCd"] or "", row["itmsNm"] or ""
    code = code[-6:]
    return (row["mrktCtg"] in ("KOSPI", "KOSDAQ") and re.fullmatch(r"[0-8][0-9A-Z]{4}0", code) is not None
            and "스팩" not in name and "리츠" not in name and not name.endswith("호"))


def kr_members(key, cache, ends, top):
    snapshots = {}
    for date in ends:
        rows = cached(cache, f"kr-day-{date}", lambda: kr_rows(key, {"basDt": date.replace("-", "")}))
        stocks = [r for r in rows if kr_common(r) and float(r["mrktTotAmt"] or 0) > 0]
        stocks.sort(key=lambda r: -float(r["mrktTotAmt"]))
        if not stocks:
            log(f"  KR {date}: no rows")
            continue
        snapshots[date] = [r["srtnCd"][-6:] for r in stocks[:top]]
    return snapshots


def kr_bars(key, cache, code, first, last):
    """A stock's daily bars from the portal (kr_series) and its last day in the data."""
    after = (dt.date.fromisoformat(last) + dt.timedelta(days=1)).isoformat()  # endBasDt is exclusive
    rows = cached(cache, f"kr-stock-{code}", lambda: kr_rows(key, {
        "likeSrtnCd": code, "beginBasDt": first.replace("-", ""), "endBasDt": after.replace("-", "")}))
    return kr_series(code, rows)


# KRX Open API: one market's every stock on one day, as the portal's rows.
KRX_API = "https://data-dbg.krx.co.kr/svc/apis/sto/"
KRX_MARKETS = {"stk_bydd_trd": "KOSPI", "ksq_bydd_trd": "KOSDAQ"}


def krx_day(key, cache, date):
    def get():
        rows = []
        for path, market in KRX_MARKETS.items():
            got = fetch(KRX_API + path + "?" + urllib.parse.urlencode({"basDd": date.replace("-", "")}),
                        headers={"AUTH_KEY": key}, gap=0.3) or {}
            for r in got.get("OutBlock_1") or []:
                num = lambda k: (r.get(k) or "0").replace(",", "")
                rows.append({"basDt": r.get("BAS_DD"), "srtnCd": r.get("ISU_CD"), "itmsNm": r.get("ISU_NM"),
                             "mrktCtg": market, "mkp": num("TDD_OPNPRC"), "clpr": num("TDD_CLSPRC"),
                             "trqu": num("ACC_TRDVOL"), "lstgStCnt": num("LIST_SHRS"), "mrktTotAmt": num("MKTCAP")})
        return rows
    return cached(cache, f"krx-day-{date}", get)


def krx_weekdays(first, last):
    d, end = dt.date.fromisoformat(first), dt.date.fromisoformat(last)
    while d <= end:
        if d.weekday() < 5:
            yield d.isoformat()
        d += dt.timedelta(days=1)


def kr_series(code, rows):
    """A stock's daily bars adjusted for splits, reverse splits and bonus issues (a day whose listed
    shares changed by a factor of at least 1.5 while the price moved about as much the other way scales
    the bars before it), the days without trading left out; and its last day in the data."""
    rows = sorted((r for r in rows if (r["srtnCd"] or "")[-6:] == code), key=lambda r: r["basDt"])
    seen, out = set(), []
    for r in rows:
        if r["basDt"] in seen:
            continue
        seen.add(r["basDt"])
        out.append(r)
    if not out:
        return [], ""
    factor = [1.0] * len(out)
    for i in range(len(out) - 1, 0, -1):
        prev, cur = out[i - 1], out[i]
        f = 1.0
        s0, s1 = float(prev["lstgStCnt"] or 0), float(cur["lstgStCnt"] or 0)
        p0, p1 = float(prev["clpr"] or 0), float(cur["mkp"] or 0) or float(cur["clpr"] or 0)
        if s0 > 0 and s1 > 0 and p0 > 0 and p1 > 0:
            r = s1 / s0
            if (r >= 1.5 or r <= 1 / 1.5) and abs((p0 / p1) / r - 1) < 0.35:
                f = 1 / r
        factor[i - 1] = factor[i] * f
    bars = []
    for r, f in zip(out, factor):
        o, c, v = float(r["mkp"] or 0), float(r["clpr"] or 0), float(r["trqu"] or 0)
        if o > 0 and c > 0 and v > 0:
            date = f"{r['basDt'][:4]}-{r['basDt'][4:6]}-{r['basDt'][6:]}"
            bars.append([date, round(o * f, 4), round(c * f, 4), round(v / f)])
    last_row = out[-1]["basDt"]
    return bars, f"{last_row[:4]}-{last_row[4:6]}-{last_row[6:]}"


# --- US: Wikipedia and Tiingo -----------------------------------------------------------------------

def without_notes(text):
    """text without its comments and references (<!-- … -->, <ref …/>, <ref …>…</ref>), over lines too."""
    lower, out, i = text.lower(), [], 0
    while i < len(text):
        found = [(p, kind) for kind, p in (("comment", lower.find("<!--", i)), ("ref", lower.find("<ref", i))) if p >= 0]
        if not found:
            out.append(text[i:])
            break
        p, kind = min(found)
        out.append(text[i:p])
        if kind == "comment":
            end = text.find("-->", p + 4)
            i = len(text) if end < 0 else end + 3
            continue
        close = text.find(">", p)
        if close < 0:
            i = len(text)
        elif text[close - 1] == "/":
            i = close + 1
        else:
            end = lower.find("</ref>", close)
            i = len(text) if end < 0 else end + len("</ref>")
    return "".join(out)


def wiki_components(content):
    content = without_notes(content)
    i = content.find("== Components")
    if i < 0:
        i = content.find("==Components")
    if i < 0:
        return None
    j = content.find("{|", i)
    k = content.find("\n|}", j)
    out = []
    for row in re.split(r"\n\|-", content[j:k])[1:]:
        cells = []
        for line in row.split("\n"):
            line = line.strip()
            if line.startswith("|") and not line.startswith("|}") and not line.startswith("|-"):
                cells += [c.strip() for c in line[1:].split("||")]
        if not cells:
            continue
        c = cells[0]
        m = (re.search(r"\{\{\s*(?:NyseSymbol|NasdaqSymbol|nyse|nasdaq|NYSE|NASDAQ)[^|]*\|\s*([A-Za-z.\-]+)", c)
             or re.search(r"\[\[[^\]|]*\|([A-Z.\-]+)\]\]", c) or re.search(r"\[https?://\S+\s+([A-Z.\-]+)\]", c))
        if m:
            c = m.group(1)
        c = re.sub(r"[\[\]'{}]", "", c).strip()
        if c:
            out.append(c)
    return out


def us_members(cache, ends):
    snapshots = {}
    for date in ends:
        rev = cached(cache, f"us-rev-{date}", lambda: fetch(WIKI_API + "?" + urllib.parse.urlencode({
            "action": "query", "prop": "revisions", "titles": "S&P 100", "rvlimit": 1, "rvdir": "older",
            "rvstart": date + "T23:59:59Z", "rvprop": "ids|timestamp|content", "rvslots": "main",
            "format": "json", "formatversion": 2}), gap=2))
        content = rev["query"]["pages"][0]["revisions"][0]["slots"]["main"]["content"]
        listed = wiki_components(content)
        if not listed or not 90 <= len(listed) <= 110:
            raise SystemExit(f"S&P 100 revision of {date}: {len(listed or [])} components parsed")
        snapshots[date] = sorted({US_ALIASES.get(s, s) for s in listed if s not in US_SECOND_CLASSES})
    return snapshots


def us_bars(token, cache, symbol, first, last):
    """A ticker's Tiingo daily bars adjusted for splits only (the later split factors divide the prices),
    from US_BARS_FROM on, and its last day in the data; none when Tiingo does not know it."""
    ticker = symbol.replace(".", "-")
    rows = cached(cache, f"us-stock-{symbol}", lambda: fetch(
        TIINGO_API + urllib.parse.quote(ticker) + "/prices?" + urllib.parse.urlencode(
            {"startDate": first, "endDate": last, "format": "json", "resampleFreq": "daily"}),
        headers={"Authorization": "Token " + token, "Content-Type": "application/json"}) or [])
    rows = sorted(rows, key=lambda r: r["date"])
    later, factors = 1.0, []
    for r in reversed(rows):
        factors.append(later)
        later *= float(r.get("splitFactor") or 1) or 1
    factors.reverse()
    bars = []
    for r, f in zip(rows, factors):
        date = r["date"][:10]
        o, c, v = float(r.get("open") or 0), float(r.get("close") or 0), float(r.get("volume") or 0)
        if date >= US_BARS_FROM.get(symbol, "") and o > 0 and c > 0 and v > 0:
            if bars and dt.date.fromisoformat(date) - dt.date.fromisoformat(bars[-1][0]) > dt.timedelta(days=60):
                break  # a long gap: another company took the ticker over (MON's SPAC after Monsanto)
            bars.append([date, round(o / f, 6), round(c / f, 6), round(v * f)])
    return bars, (bars[-1][0] if bars else "")


# --- the file -----------------------------------------------------------------------------------------


def delisted(out, ends_of, days):
    """A stock whose data ends before the newest day any of ends_of reaches (the source's lag aside) is
    delisted on the next trading day after its last."""
    newest = max((d for d in ends_of.values() if d), default="")
    for symbol, last in ends_of.items():
        if last and last < newest:
            out["delisted"][symbol] = next_day(days, last) or (dt.date.fromisoformat(last) + dt.timedelta(days=1)).isoformat()


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--db", required=True, help="a copy of the database (its index bars give the trading days)")
    p.add_argument("--cache", required=True, help="directory for the answers (market data: outside the repository)")
    p.add_argument("--out", required=True, help="the universe file to write (.json or .json.gz)")
    p.add_argument("--from", dest="first", default="2016-11-01", help="first month end to take, YYYY-MM-DD")
    p.add_argument("--kr-top", type=int, default=122, help="KR members: the first this many by market value")
    a = p.parse_args()
    os.makedirs(a.cache, mode=0o700, exist_ok=True)
    db = sqlite3.connect(f"file:{a.db}?mode=ro", uri=True)
    stored = stored_symbols(db)
    out = {"members": {}, "bars": {}, "delisted": {}}

    krx = os.environ.get("KRX_OPENAPI_KEY", "").strip()
    # The portal issues its key encoded and decoded; queries are encoded here.
    portal = "" if krx else urllib.parse.unquote(env_key("DATA_GO_KR_API_KEY", "KR from the public data portal"))
    if not krx and not portal:
        log("warning: KRX_OPENAPI_KEY is empty too: no KR members")
    if krx or portal:
        days = trading_days(db, "KOSPI")
        ends = month_ends(days, a.first)
        first = (dt.date.fromisoformat(ends[0]) - dt.timedelta(days=400)).isoformat()
        log(f"KR: {len(ends)} month ends from {'KRX Open API' if krx else 'the public data portal'}")
        if krx:
            by_code, snapshots = {}, {}
            for i, date in enumerate(krx_weekdays(first, days[-1])):
                rows = krx_day(krx, a.cache, date)
                for r in rows:
                    by_code.setdefault((r["srtnCd"] or "")[-6:], []).append(r)
                if date in ends and rows:
                    ranked = sorted((r for r in rows if kr_common(r) and float(r["mrktTotAmt"]) > 0),
                                    key=lambda r: -float(r["mrktTotAmt"]))
                    snapshots[date] = [r["srtnCd"][-6:] for r in ranked[:a.kr_top]]
                if (i + 1) % 250 == 0:
                    log(f"  KRX days {i + 1}")
        else:
            snapshots = kr_members(portal, a.cache, ends, a.kr_top)
        members = spans_of(snapshots, days)
        out["members"]["KR"] = members
        missing = sorted(s for s in members if s not in stored)
        log(f"KR: {len(members)} members ever, {len(missing)} without stored candles")
        ends_of = {}
        for i, code in enumerate(missing):
            if krx:
                bars, last = kr_series(code, by_code.get(code, []))
            else:
                bars, last = kr_bars(portal, a.cache, code, first, days[-1])
            if bars:
                out["bars"][code] = bars
            ends_of[code] = last
            if (i + 1) % 25 == 0:
                log(f"  KR bars {i + 1}/{len(missing)}")
        delisted(out, ends_of, days)

    days = trading_days(db, "SPX")
    ends = month_ends(days, a.first)
    log(f"US: {len(ends)} month ends")
    members = spans_of(us_members(a.cache, ends), days)
    out["members"]["US"] = members
    missing = sorted(s for s in members if s not in stored)
    log(f"US: {len(members)} members ever, {len(missing)} without stored candles")
    token = env_key("TIINGO_API_KEY", "US bars of the members the database lacks")
    if token:
        first = (dt.date.fromisoformat(ends[0]) - dt.timedelta(days=400)).isoformat()
        ends_of = {}
        for symbol in missing:
            bars, last = us_bars(token, a.cache, symbol, first, days[-1])
            if bars and members[symbol][-1]["to"] and bars[0][0] >= members[symbol][-1]["to"]:
                bars = []  # the ticker's bars start after its membership: another company's (MON)
            if bars:
                out["bars"][symbol] = bars
                ends_of[symbol] = last
        delisted(out, ends_of, days)

    priced = sum(1 for m in out["members"].values() for s in m if s in stored or s in out["bars"])
    total = sum(len(m) for m in out["members"].values())
    log(f"members {total}, with bars {priced}, delisted {len(out['delisted'])}")
    opener = gzip.open if a.out.endswith(".gz") else open
    with opener(a.out, "wt") as f:
        json.dump(out, f, separators=(",", ":"))
    os.chmod(a.out, 0o600)


if __name__ == "__main__":
    main()
