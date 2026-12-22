#!/usr/bin/env python3
"""Build the point-in-time universe file of the strategies' backtest (docs/trading.md 11 '시점별 종목 범위').

The file names, for each market, the stocks of the grade universe as of each month end (members from
the next trading day on), the daily bars of the members the database copy has no candles of, and the
delistings. The backtest reads it with -universe. Everything it holds comes from market data: keep it
and the cache outside the repository.

    python3 scripts/pit-universe.py --db <stocks.db copy> --cache <dir> --out <file.json.gz>

Keys come from the environment, the server's names (deploy/server.env.example), and are never printed:
KRX_OPENAPI_KEY, TIINGO_API_KEY. A source without its key is skipped with a warning. Every answer is
cached in --cache and never asked again.

Sources (terms checked 2026-12-22, docs/trading.md 11):
- KR members and bars: KRX Open API (KRX_OPENAPI_KEY; 유가증권·코스닥 일별매매정보, one call a market a
  weekday, 2010 on, 10,000 calls a key a day: --krx-calls stops a run below that, and the next run goes
  on from the cache). Each month's last trading day, the KOSPI and KOSDAQ common stocks (no preferred
  shares, SPACs, REITs or foreign issuers) ranked by market value; the first --kr-top are members. The
  prices are as traded: a day whose base price (its close less its change) is not the close before
  scales the bars before it (splits, reverse splits, bonus and rights issues, capital reductions).
  Without the key there is no KR part.
- US members: the English Wikipedia article 'S&P 100' as its newest revision at each month end showed
  it (CC BY-SA 4.0, the Wikimedia API). Old tickers map to today's (aliases), one share class a company.
- US bars: Tiingo's daily prices (TIINGO_API_KEY, adjusted for splits only here). Without it only the
  cached ones are read and the other members the database lacks stay without bars.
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
                if not e.headers.get("Retry-After"):
                    raise SystemExit("the source's limit is reached (http 429): run again later, the answers so far are cached")
                time.sleep(int(e.headers["Retry-After"]))
        except (urllib.error.URLError, TimeoutError, json.JSONDecodeError) as e:
            log(f"  {type(e).__name__}, try {attempt + 1}")
        time.sleep(5 * (attempt + 1))
    raise SystemExit("a request kept failing")


def cache_path(cache, name):
    return os.path.join(cache, name + ".json.gz")


def cached(cache, name, make):
    path = cache_path(cache, name)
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
    """The last of days in each month from first on."""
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


# --- KR: the KRX Open API ---------------------------------------------------------------------------

KRX_API = "https://data-dbg.krx.co.kr/svc/apis/sto/"
KRX_MARKETS = {"stk_bydd_trd": "KOSPI", "ksq_bydd_trd": "KOSDAQ"}
# What a row keeps: code, name, division, open, close, change from the day before, volume, listed
# shares, market value.
KRX_FIELDS = ("ISU_CD", "ISU_NM", "SECT_TP_NM", "TDD_OPNPRC", "TDD_CLSPRC", "CMPPREVDD_PRC", "ACC_TRDVOL",
              "LIST_SHRS", "MKTCAP")


class Calls:
    """The KRX calls a run may still make (a key's day allows 10,000)."""

    def __init__(self, left):
        self.left = left

    def take(self):
        if self.left <= 0:
            raise SystemExit("KRX: --krx-calls used up: run again tomorrow, the days so far are cached")
        self.left -= 1


def krx_day(key, cache, date, calls):
    """Every KOSPI and KOSDAQ stock's row of date (none on a holiday): KRX_FIELDS and MKT, its market."""
    def get():
        rows = []
        for path, market in KRX_MARKETS.items():
            calls.take()
            got = fetch(KRX_API + path + "?" + urllib.parse.urlencode({"basDd": date.replace("-", "")}),
                        headers={"AUTH_KEY": key}) or {}
            rows += [{"MKT": market, **{k: r.get(k) for k in KRX_FIELDS}} for r in got.get("OutBlock_1") or []]
        return rows
    return cached(cache, f"krx-day-{date}", get)


def krx_weekdays(first, last):
    d, end = dt.date.fromisoformat(first), dt.date.fromisoformat(last)
    while d <= end:
        if d.weekday() < 5:
            yield d.isoformat()
        d += dt.timedelta(days=1)


def num(row, key):
    try:
        return float((row.get(key) or "0").replace(",", ""))
    except ValueError:
        return 0.0


def kr_common(row):
    """A common stock of a domestic issuer: no preferred share (a code not ending in 0), SPAC, REIT, ship
    fund or foreign issuer (codes from 9)."""
    code, name = row["ISU_CD"] or "", row["ISU_NM"] or ""
    return (re.fullmatch(r"[0-8][0-9A-Z]{4}0", code) is not None and "SPAC" not in (row["SECT_TP_NM"] or "")
            and "스팩" not in name and "리츠" not in name and not name.endswith("호"))


def kr_series(rows):
    """A stock's daily bars from its (date, row) pairs, oldest first, and its last listed day (its last
    row). The prices are as traded, so a day whose base price (its close less its change) is not the
    latest close before it scales the prices before it by base / close and their volumes the other way:
    splits, reverse splits, bonus and rights issues, capital reductions, spin-offs. Days without trading
    are left out."""
    if not rows:
        return [], ""
    closes = [num(r, "TDD_CLSPRC") for _, r in rows]
    step, before = [1.0] * len(rows), 0.0
    for i, (_, r) in enumerate(rows):
        base = closes[i] - num(r, "CMPPREVDD_PRC")
        if before > 0 and closes[i] > 0 and base > 0 and abs(base - before) >= 1:
            step[i] = base / before
        if closes[i] > 0:
            before = closes[i]
    bars, later = [], 1.0
    for i in range(len(rows) - 1, -1, -1):
        date, r = rows[i]
        o, c, v = num(r, "TDD_OPNPRC"), closes[i], num(r, "ACC_TRDVOL")
        if o > 0 and c > 0 and v > 0:
            bars.append([date, round(o * later, 4), round(c * later, 4), round(v / later)])
        later *= step[i]
    bars.reverse()
    return bars, rows[-1][0]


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
    p.add_argument("--krx-calls", type=int, default=9000, help="KRX calls a run may make (a key's day allows 10,000)")
    a = p.parse_args()
    os.makedirs(a.cache, mode=0o700, exist_ok=True)
    db = sqlite3.connect(f"file:{a.db}?mode=ro", uri=True)
    stored = stored_symbols(db)
    out = {"members": {}, "bars": {}, "delisted": {}}

    krx = env_key("KRX_OPENAPI_KEY", "KR members")
    if krx:
        stored_days = trading_days(db, "KOSPI")
        start = (dt.date.fromisoformat(a.first) - dt.timedelta(days=400)).isoformat()
        weekdays = list(krx_weekdays(start, stored_days[-1]))
        new = sum(1 for d in weekdays if not os.path.exists(cache_path(a.cache, f"krx-day-{d}")))
        log(f"KR: {len(weekdays)} weekdays from {start} on the KRX Open API, {new} not cached")
        calls, days = Calls(a.krx_calls), []
        for i, date in enumerate(weekdays):
            if krx_day(krx, a.cache, date, calls):
                days.append(date)
            if (i + 1) % 250 == 0:
                log(f"  KRX days {i + 1}/{len(weekdays)}")
        empty = sorted(set(stored_days) & set(weekdays) - set(days))
        if empty:
            log(f"warning: KRX has no rows on {len(empty)} days the database's KOSPI traded: {', '.join(empty[:5])}")
        snapshots = {}
        for date in month_ends(days, a.first):
            ranked = sorted((r for r in krx_day(krx, a.cache, date, calls) if kr_common(r) and num(r, "MKTCAP") > 0),
                            key=lambda r: -num(r, "MKTCAP"))
            snapshots[date] = [r["ISU_CD"] for r in ranked[:a.kr_top]]
        members = spans_of(snapshots, days)
        out["members"]["KR"] = members
        missing = {s for s in members if s not in stored}
        log(f"KR: {len(members)} members ever, {len(missing)} without stored candles")
        by_code = {}
        for date in days:
            for r in krx_day(krx, a.cache, date, calls):
                if r["ISU_CD"] in missing:
                    by_code.setdefault(r["ISU_CD"], []).append((date, r))
        ends_of = {}
        for code in sorted(missing):
            bars, last = kr_series(by_code.get(code, []))
            if bars:
                out["bars"][code] = bars
            ends_of[code] = last
        delisted(out, ends_of, days)

    days = trading_days(db, "SPX")
    ends = month_ends(days, a.first)
    log(f"US: {len(ends)} month ends")
    members = spans_of(us_members(a.cache, ends), days)
    out["members"]["US"] = members
    missing = sorted(s for s in members if s not in stored)
    log(f"US: {len(members)} members ever, {len(missing)} without stored candles")
    token = os.environ.get("TIINGO_API_KEY", "").strip()
    first = (dt.date.fromisoformat(ends[0]) - dt.timedelta(days=400)).isoformat()
    ends_of, lacking = {}, 0
    for symbol in missing:
        if not token and not os.path.exists(cache_path(a.cache, f"us-stock-{symbol}")):
            lacking += 1
            continue
        bars, last = us_bars(token, a.cache, symbol, first, days[-1])
        if bars and members[symbol][-1]["to"] and bars[0][0] >= members[symbol][-1]["to"]:
            bars = []  # the ticker's bars start after its membership: another company's (MON)
        if bars:
            out["bars"][symbol] = bars
            ends_of[symbol] = last
    if lacking:
        log(f"warning: TIINGO_API_KEY is empty: {lacking} US members the database lacks and the cache does not hold stay without bars")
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
