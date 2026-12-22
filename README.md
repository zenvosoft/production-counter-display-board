# Production Counter Display Board

Shows target against actual on a large screen at every production line. The target follows the clock, the planned rate, the breaks and the changeovers, so people always see where the line should be now, not only what is due at the end of the shift.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run
through its pages, forms and API with test data, and by unit tests for the target calculation. It has not
been used in production and was not tested with real controllers or television screens: try it with your
own data and devices first.

## Features

- **Line screen** with target, actual, difference, percent of target, expected result at the end of the shift and one tile for each hour. It reloads every 5 seconds and shows a warning when the connection is lost.
- **Overview screen** with every line, optionally of one area.
- **Moving target**: planned pauses and changeovers do not count against the crew. The target changes with the product.
- **Counting** by pulse, by the running total of a machine counter, or by hand with large buttons on a tablet.
- **Safe counter reading**: rollover, reset to zero, unbelievable steps and repeated messages are handled.
- **Nothing gets lost**: pieces counted while no shift was open wait on the line until a shift covers their time.
- **Hour-by-hour board** with reasons and actions for missed pieces.
- **Stopped line** warning when no piece arrives for several planned cycles of working time.
- **Shift plans** with breaks and night shifts. A plan can open its shift by itself.
- **Order progress** over all shifts, and messages to a line that end at a set time.
- **Sign-off** by a shift leader, corrections with a reason, reports by line, product, day and loss reason, and CSV export.

## How it works

1. A shift leader adds the lines, the products with their planned seconds for one piece, the shift plans and a short list of loss reasons.
2. Someone opens the shift with the first product. An automatic plan does this alone and continues the last product.
3. The controller or a person sends counts. The screens follow.
4. The operator changes the product when the line changes over, and explains missed pieces hour by hour.
5. After the end, a shift leader signs the shift off. The counts are then frozen.

## Rules and formulas

- Target now = sum over the products of the shift: working time so far ÷ planned seconds for one piece. Only whole pieces that are already due count.
- Working time excludes planned breaks, added planned pauses and the planned changeover minutes. Overlapping pauses are subtracted once. A breakdown is not a planned pause: it stays visible as missed pieces.
- Percent of target = good ÷ target × 100. Scrap is never counted as good.
- Colour: green from 95 %, yellow from 85 %, red below. Both limits can be changed under Display rules.
- Stopped = no good piece for 3 planned cycles of working time, but at least 120 seconds. Both values can be changed.
- Expected at the end = good so far + good pieces for one working hour so far × working hours left.
- Hour target = target at the end of the hour − target at its start, so the hours add up to the shift.
- Missed pieces = hour target − good pieces in that hour. Pieces made up later do not cancel a missed hour.
- A shift can be signed off when it is over and every hour below the green limit is explained. The second condition can be switched off.
- One line has one shift at a time, of at most 16 hours. The planned rate is copied into the shift, so later changes to a product do not rewrite old targets.
- At sign-off the counts of each minute are summed up by hour and product. This keeps the data small.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8049 and enter the setup code printed in the terminal.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8049` | listen address; use `0.0.0.0:8049` for screens in the network |
| `PUBLIC_BOARD` | – | `true` shows `/display` without sign-in, for screens without a user |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

For a television, open `/display/1` (the address of the line screen) in a browser in full-screen mode. `/display` shows all lines and `/display?area=Packing` one area. Without `PUBLIC_BOARD=true` the browser must be signed in, and a session ends after 12 hours.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Board | `/dashboard` | Viewer |
| Shifts | `/shifts` | Viewer |
| Lines | `/lines` | Viewer |
| Products and rates | `/products` | Viewer |
| Reports | `/reports` | Viewer |
| Shift plans | `/plans` | Shift leader |
| Loss reasons | `/reasons` | Shift leader |
| Display rules | `/settings` | Shift leader |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see boards, shifts, reports and screens |
| Line operator | also open shifts, count, change the product, explain missed pieces, set messages |
| Shift leader | also lines, products, plans, reasons, rules, planned pauses, corrections, sign-off |
| Administrator | also users, API tokens, audit trail, backup |

## API

Create a token with the role Line operator under API tokens. A viewer token is enough to read.

    TOKEN=...
    BASE=http://127.0.0.1:8049/api/v1

    # one stroke of the machine; the line multiplies it by its pieces per pulse
    curl -X POST $BASE/lines/PRESS-2/pulse -H "Authorization: Bearer $TOKEN" -d '{"good":1}'

    # scrap, and a buffered pulse with its own time (at most 7 days old)
    curl -X POST $BASE/lines/PRESS-2/pulse -H "Authorization: Bearer $TOKEN" -d '{"good":0,"scrap":1,"at":"2026-01-31T14:05:00Z"}'

    # better: the running total of the machine counter, for example every 5 seconds
    curl -X POST $BASE/lines/PRESS-2/total -H "Authorization: Bearer $TOKEN" -d '{"total":65532}'
    {"added":8,"line":"PRESS-2","signal":"green","target":120,"actual":124,"difference":4,"percent":103.3,...}

    # one line as JSON, and as plain text for a simple LED display
    curl $BASE/lines/PRESS-2 -H "Authorization: Bearer $TOKEN"
    curl $BASE/lines/PRESS-2/text -H "Authorization: Bearer $TOKEN"
    T000120 A000124 D+000004 P103 green

Prefer the running total: a lost or repeated message does no harm. The first reading only sets the start value. A lower reading is a rollover when the line has a counter range, and a reset to zero otherwise. A pulse is counted each time it is sent, so do not repeat it after a timeout.

Signals: `none`, `start`, `green`, `yellow`, `red`, `stopped`, `break`.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/lines` | Viewer |
| GET | `/api/v1/lines/{code}` | Viewer |
| GET | `/api/v1/lines/{code}/text` | Viewer |
| POST | `/api/v1/lines/{code}/pulse` | Line operator |
| POST | `/api/v1/lines/{code}/total` | Line operator |
<!-- /endpoints -->

## Limits

- There is no PLC driver. A controller, gateway or small script must call the API. A sensor cannot be wired to this program directly.
- The screen is a web page. Driving an LED display with its own protocol is not included; the text address above is a starting point.
- Machine counts are stored by minute and are not repeated one by one in the audit trail. Manual counts, corrections, counter resets and rollovers are in it.
- The board does not calculate OEE and does not record each stop. It shows pieces against plan.
- A shift works with the clock of the server. Set its time zone to the zone of the plant.
- Speed was not measured with many lines or years of data.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
