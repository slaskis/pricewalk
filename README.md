# Open Price Index

A price index built by wandering web shops. One Go binary, no dependencies, no server, no database. A daily GitHub Actions run does the work, and git keeps the history.

It follows fishing gear, video games, pet supplies, small appliances, power tools, headphones and speakers, toys, and coffee, in North America (US, Canada) and Europe (Austria, Denmark, France, Germany, Ireland, the Netherlands, Norway, Sweden, UK).

## Start it

1. Push this to a public GitHub repo. Standard runners are free there.
2. In Settings > Pages, set the source to **GitHub Actions**.
3. Optional: give it a model. Either run `claude setup-token` and save the result as the secret `CLAUDE_CODE_OAUTH_TOKEN` to use your Claude subscription, or add an `ANTHROPIC_API_KEY`. If both are there, the subscription wins. Without either, everything runs except finding new shops, writing rules for shops with no structured data, and checking that new products belong to the topic.
4. In the Actions tab, run **walk** once by hand. After that it runs daily.

To see what the extractor makes of a page: `go run . -check https://shop.example/some-product`

## How it works

1. **Find shops.** Some topics have seeds in the config. At most every three days, for each country where fewer shops than its share of `target_shops` gave us products, a model searches the web for more, independent specialists first. A shop that turns out to have no readable products is dropped.
2. **Wander.** In each shop the crawler follows random links, favouring ones that mention a category, and keeps a limited number of products per category (8 to 25). Links that look like products another shop sells jump the queue and get extra room, since a purely random walk gives shops almost nothing in common. Keywords guess each new product's category, and a small model checks that guess once and throws out what doesn't belong.
3. **Read prices.** Every variant on a page is recorded, not just one. Sources in order: JSON-LD, microdata, Shopify's own variant list, meta tags. If a shop has none, or a redesign breaks things, a small model writes one regular expression, which must work on at least two pages before it is kept.
4. **Look back.** The same extractor reads old copies of the same pages from Common Crawl, up to 36 snapshots. This is spread over several runs.
5. **Match.** The same variant in different shops is joined by barcode, then by brand and part number. For pages that look alike but share no codes, a model is asked once, and its answer is stored in `matches.json`. It can't join two variants whose barcodes differ.
6. **Publish.** An index page and a comparison page.

Each publish also checks two things and shows a warning on the page of the run: whether the index would move tomorrow with no price changed, and whether a large part of one shop moved by the same ratio. A person has to look; nothing is blocked. It also writes `health.json` (and a Markdown table on the GitHub Actions run page) showing which country and category lines are live, which are waiting for more shops or products, shop status counts, and barcode/part-number coverage.

## The index

A chained Jevons index with fixed category weights. Each product is only compared with its own earlier price, in its own currency, so the index needs no matching or currency conversion. The comparison page does use both; its rates come from the European Central Bank.

- All variants of a product share one vote.
- A product not seen today keeps its last price, for 45 days (400 for the sparse Common Crawl data).
- Pack sizes in names ("10 pk", "150 yds") turn prices into unit prices, so a shrinking pack counts as a rise.
- A price that more than triples or falls below a third must be seen twice before it counts.
- A category starts at 100 once it has 30 products from at least three shops.

What it can't tell you:

- **History is biased.** It only covers products still sold when the panel started, so discontinued and cleared-out items are missing.
- **Past values can change** while the Common Crawl reading is still under way, because the index is recalculated from all prices each run.
- **Old changes land late.** Snapshots are sparse, so a rise shows on the date it was next seen. Expect a visible step on the first live day, when every product catches up at once.
- **Weights are guesses.** Nobody measured how much anglers spend on each category. Edit `weight` in the config.
- **It sees list prices online,** not shipping, tax, coupons or what people really paid.
- **Relaunches are missed.** An old model replaced by a dearer new one is not counted as a rise.

## Being a good guest

All markets run in one process with one timer per shop, so a shop in several markets still gets one visitor. If it turns one market away, the others leave too.

Shops that price by visitor location are asked for their home country, since GitHub's machines are in the US.

It follows robots.txt, reads the sitemap that a shop publishes for search engines, names itself and links to the repo, and waits at least 10 seconds between pages. A shop that turns it away is left alone for the day, and for good after three days in a row. To drop a shop, set its `status` to `refused` in `data/<market>/shops.json`. Check the terms of the shops you follow.

## Add a market

A market is a topic in a region. Copy `config/pets.json` to, say, `config/coffee.json`, and change the name, topic, COICOP code and categories. With a model, no seeds are needed. Its markets are then `coffee-na` and `coffee-eu`. To run just one: `go run . -only coffee-eu`.

Patterns are matched without accents, so write `hundbadd` for `hundbädd`. In German and Swedish, product words are often glued together: `\\w*rolle` catches `Spinnrolle`.

For a new country, add it to `countries.go` (name, currency, language, URL locales and VAT rates) and list its code in `config/regions.json`. When a VAT rate changes, add a step there with its date and leave the old one, so that past prices keep theirs. Its words for cart, account, used and pack belong in `extract.go`.

Optional config for topics that need it:

- `vat` on a category: `food` or `petfood`, for goods with their own VAT rate.
- `contents`: true for goods sold by weight or volume, so that "12 kg" counts as a pack size.
- `exclude`: a pattern for product names to leave out.
- `ignore`: words, such as platform names, that say nothing about which product it is.
- `traits`: named patterns, such as platforms and editions. Two variants only match by a model's say-so when they agree on every trait. A shared barcode still wins, unless the price is more than 25% apart as well. The same goes for pack sizes, since some shops reuse a single item's barcode for a multipack.

Used, refurbished and open-box offers are recognised from the option, name, address or page data. They are compared only with each other and stay out of the index. A shop that sells used goods without saying so can't be told apart.

The words and patterns apply to every country, so a word for one language can
change how products in another are read. `./compare.sh` lists every stored
product that is read differently than on `main`.

## Files

    config/<topic>.json           what to follow, and in which regions
    data/<market>/shops.json      shops and any learned rules
    data/<market>/products.jsonl  the panel
    data/<market>/prices/         one line per price change (or 30 quiet days), one file per month
    data/<market>/matches.json    variants a model judged equal, by page pair; edit to correct it
    site/                         the web pages

## Open data

The [Data page](https://slaskis.github.io/pricewalk/data.html) has a daily download per market: offers, price history and index as CSV, with a description of every column. [METHOD.md](METHOD.md) says how it is measured and what it gets wrong.

To add a market, give its config the right COICOP 2018 sub-class in `coicop`. A category can override it.

## Licence

The code is [MIT](LICENSE). The data, meaning everything under `data/` and the published downloads, is [CC0](data/LICENSE): no conditions. The exception is `data/official.json` and the `official` part of `index.json`, which are from Eurostat under CC BY 4.0. CC0 only waives the rights this project holds, not any that shops may have in their own catalogues.

## Search

After each run, `sqlite3` builds one `search.db` per market, with full-text search. The Compare page downloads it whole and queries it in the browser with SQLite's own WebAssembly build, so there is no server. If a database outgrows that, the next step is fetching only parts of it with range requests.

It is an ordinary SQLite file, so you can download it from the page and ask your own questions:

```sql
-- the cheapest shop for each variant sold in two or more
select i.name, o.label, o.shop, o.cur, min(o.eur) as eur
from offer o join item i on i.id = o.item
where o.out = 0 group by o.item, o.row having count(distinct o.shop) > 1;
```

`eur` is the price in euros, for comparing across currencies. The `price` table holds each offer's history; `old = 1` marks prices from Common Crawl.
