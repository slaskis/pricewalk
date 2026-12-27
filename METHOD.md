# How the Open Price Index measures prices

The Open Price Index is an experimental price index for everyday goods, built from prices that shops publish on their own websites. It is not an official statistic.

## Collecting

- A crawler wanders each shop's own links at random, favouring links that mention a category, and follows a limited number of products per shop and category.
- It returns to those products once a day and reads the price of every variant.
- It obeys robots.txt, waits at least 10 seconds between pages, names itself, and leaves shops that turn it away.
- Prices are as listed, in the shop's own currency and for buyers in its own country, before shipping. US prices exclude sales tax and Canadian prices exclude GST, PST and HST. Prices in Europe include VAT, and a VAT change moves the index.
- **Prices without tax are our calculation.** European shops must show the price with VAT, but not the rate. We take VAT off at the country's official rate for that kind of goods on that date. Coffee and pet food have their own rates in some countries. The rates are in [vat.go](https://github.com/slaskis/pricewalk/blob/main/vat.go). Products with an unusual rate will be slightly off, such as fresh meat for dogs in the UK, which has no VAT.
- A few European shops show prices without VAT. We recognise them by odd prices that become even with VAT added, such as 832.50 plus 20%, and add it. Where VAT is 25% that would mistake a 20% sale for a missing tax, so there we only do it for shops we have checked by hand. `vat_added` marks them in the data.
- The index without tax only parts from the normal one when a rate changes. The gap then shows how much of the change shops passed on.
- Europe and North America are compared without tax. American and Canadian prices are already listed that way.
- Products that turn out not to belong to the market are left out of the data.
- Older prices come from copies of the same pages in Common Crawl.
- A price is stored when it changes, or after 30 days without a change. Between two rows, the earlier price still applies.

## The index

- It is a chained Jevons index. Each product is compared with its own previous price, and the geometric mean of those ratios moves the category.
- A product's variants are averaged first, so 60 colours of one lure count once.
- Categories are combined with fixed weights.
- Every series is 100 on its first date, when the category reached 30 products from at least three shops.
- A product that isn't seen keeps its last price for 45 days, or 400 days if that price is from Common Crawl.
- A sold-out product waits outside the index, so clearance prices don't move it. When it is back within that time, it is compared with its last price in stock.
- A price that more than triples, or falls below a third, counts only once it has been seen twice.
- Pack sizes are used where the name states them, so a smaller pack at the same price is a rise. For pet supplies that includes weight and volume. When only the size changes, and by more than three times, it was almost certainly read wrong before, so the product starts over instead of moving the index.
- Used, refurbished and open-box offers are in the data but not in the index.
- The band around each value shows how much it rests on the shops and products we happened to find. We compute the index 100 more times with random weights for shops and for products within them, and show the middle 90%. It doesn't cover what all our shops have in common, such as allowing crawlers.
- A chained index can drift when products join between a sale and its end. As a check, each category's last value is also computed by fitting all months at once (time-product dummies), which drifts less. It is `fitted` in `index.json`. On 27 December 2026 the largest gap was 7.7 points, for puzzles in Europe: 122.4 chained and 130.1 fitted, with a band from 104 to 142. Many of one Dutch shop's archived prices were about 60% below today's, which looks like an old sale. The next largest gap was 2.2 points.

## Next to official statistics

For Austria, Denmark, France, Germany, Ireland, the Netherlands, Norway and Sweden, the site shows Eurostat's price index (HICP, dataset [prc_hicp_minr](https://ec.europa.eu/eurostat/databrowser/product/view/prc_hicp_minr)) for the same COICOP class. It rests on much better samples, so where the two part for long, ours is probably wrong. Its classes are often wider than our topics: sporting equipment is more than fishing gear. It is only shown beside our index, never mixed into it.

## Matching between shops

Offers are matched by barcode, then by brand and maker's code, then by a language model that compares the remaining likely pairs. New and used are never matched. Editions, platforms and pack sizes must agree too, except that a shared barcode is trusted when only the wording differs and the prices are within 25%. Matching is not used in the index, so a wrong match cannot move it.

## Classification

Each category has a COICOP 2018 code (a series that spans several has their common group), the classification used for official consumer price statistics. Keywords make a first guess at a product's category, and a language model checks each new product once.

## Known weaknesses

- **The sample is small and not random.** It covers shops that allow crawlers and publish readable prices. Large chains are under-represented.
- **The weights are guesses.** They are not based on household spending.
- **Series start late on purpose.** A category gets an index once 30 of its products, from at least three shops, have prices. Before that, a few clearance sales could double it, or the line would be one shop's price list. The band can't warn of that, since it only sees how shops differ.
- **History is biased.** Common Crawl prices only cover products still on sale when this project started, and there are very few from 2026. Changes appear on the date they were next seen, which can be months late.
- **New models are not linked to old ones.** If a dearer model replaces an old one, that rise is missed. Goods that launch high and get discounted, such as games, will tend to show falling prices.
- **Listed is not paid.** Coupons, member prices and shipping are not seen.
- **Past values can change** while old prices are still being added, because the whole index is recalculated every day.

## Licence

Eurostat's figures are theirs, under CC BY 4.0. Everything else is ours: the data is released under CC0 1.0: use it for anything, with no conditions. Credit is welcome but not required. CC0 can only waive the rights this project itself holds. Product names and trademarks belong to their owners, and shops may hold rights of their own in their catalogues.
