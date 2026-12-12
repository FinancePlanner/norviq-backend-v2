#!/usr/bin/env python3 -I
"""Regenerate internal/platform/marketdata/us_large_caps.json (movers + heatmap).

S&P 500 constituents and GICS sectors (Wikipedia) -> Finnhub profile2 market cap (USD millions)
-> US-domiciled, one share class per company -> top 150 by cap -> every symbol
validated against Yahoo spark (price and previous close present).
Writes JSON to argv[1]. The Finnhub key is read from the FINNHUB_API_KEY env
(free tier: 60 calls/min, so a run takes about 10 minutes). Profiles are
cached next to the output, so an interrupted run resumes.

  FINNHUB_API_KEY=... python3 -I scripts/gen-us-large-caps.py \
      internal/platform/marketdata/us_large_caps.json
"""
import html, json, os, re, sys, time, urllib.request, urllib.parse

UA = "Mozilla/5.0"
KEY = os.environ["FINNHUB_API_KEY"]
OUT = sys.argv[1]
TOP = 150


def get(url, timeout=20):
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return r.read().decode("utf-8")


page = get("https://en.wikipedia.org/wiki/List_of_S%26P_500_companies")
table = page[page.index('id="constituents"'):]
table = table[: table.index("</table>")]
syms, sector = [], {}
for row in re.findall(r"<tr[^>]*>(.*?)</tr>", table, re.S)[1:]:
    cells = [html.unescape(re.sub(r"<[^>]+>", "", c)).strip() for c in re.findall(r"<td[^>]*>(.*?)</td>", row, re.S)]
    if len(cells) < 3 or not cells[0]:
        continue
    syms.append(cells[0])
    sector[cells[0]] = cells[2]  # Symbol, Security, GICS Sector, ...
print("constituents:", len(syms), file=sys.stderr)
if len(syms) < 480:
    sys.exit("too few constituents parsed")

CACHE = OUT + ".profiles.json"
cache = json.load(open(CACHE)) if os.path.exists(CACHE) else {}
rows = []
for i, s in enumerate(syms):
    fs = s.replace("-", ".")  # Finnhub uses BRK.B
    if s in cache:
        rows.append(cache[s]); continue
    for attempt in range(3):
        try:
            p = json.loads(get(f"https://finnhub.io/api/v1/stock/profile2?symbol={urllib.parse.quote(fs)}&token={KEY}"))
            break
        except Exception as e:
            time.sleep(5)
    else:
        print("profile failed", s, file=sys.stderr)
        p = {}
    time.sleep(1.1)
    cap = p.get("marketCapitalization") or 0
    rows.append({"yahoo": s.replace(".", "-"), "display": s.replace("-", "."), "name": (p.get("name") or "").strip(),
                 "country": p.get("country") or "", "capM": cap})
    cache[s] = rows[-1]
    json.dump(cache, open(CACHE, "w"))
    if i % 50 == 0:
        print(i, s, cap, file=sys.stderr)

missing = [r["display"] for r in rows if not r["capM"]]
print("no cap:", missing, file=sys.stderr)
us = [r for r in rows if r["country"] == "US" and r["capM"] > 0]
us.sort(key=lambda r: -r["capM"])
# one share class per company: keep the larger-cap listing of a repeated name
seen, uniq = set(), []
for r in us:
    k = r["name"].lower()
    if k in seen:
        continue
    seen.add(k)
    uniq.append(r)
top = uniq[:TOP + 10]  # spare rows in case validation drops some

ok = []
for i in range(0, len(top), 20):
    chunk = top[i:i + 20]
    d = json.loads(get("https://query1.finance.yahoo.com/v8/finance/spark?symbols="
                       + ",".join(r["yahoo"] for r in chunk) + "&range=1d&interval=1d"))
    for r in chunk:
        v = d.get(r["yahoo"]) or {}
        if v.get("chartPreviousClose") and (v.get("close") or [None])[-1]:
            ok.append(r)
        else:
            print("spark missing", r["yahoo"], file=sys.stderr)
    time.sleep(0.5)
ok = ok[:TOP]
print("final:", len(ok), "first", ok[0], "last", ok[-1], file=sys.stderr)
json.dump({"source": "S&P 500 constituents and GICS sectors (Wikipedia), Finnhub profile2 market cap, US-domiciled, one share class per company, top 150, Yahoo spark checked",
           "asOf": time.strftime("%Y-%m-%d"),
           "rows": [{"symbol": r["yahoo"], "name": r["name"], "sector": sector.get(r["display"]) or sector.get(r["yahoo"]) or "Other",
                     "marketCap": round(r["capM"] * 1e6)} for r in ok]},
          open(OUT, "w"), indent=1)
open(OUT, "a").write("\n")
