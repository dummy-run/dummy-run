# High Street

Three small made-up sites to send a visitor round. Each looks fine and has one planted fault. The examples on
[dummyrun.dev](https://dummyrun.dev) are real runs on these pages.

```sh
go run ./examples/highstreet
```

The sites listen on `http://127.0.0.1:8090`. Add `-fixed` to serve them without the faults and
send the same visitor back. Nothing is stored and no money moves.

| Site | Address | Job | Visitor |
|---|---|---|---|
| Moss & Kettle, a tea shop | `/shop/` | [Buy some tea](cast/keyboard-only-user/scenarios/01-buy-some-tea.md) | `keyboard-only-user` |
| Larkfield Physio, a clinic | `/clinic/` | [Book a visit](cast/large-text-phone/scenarios/01-book-a-visit.md) | `large-text-phone` |
| Bramble Bank, a hedgehog rescue | `/rescue/` | [Give ten pounds](cast/first-time-visitor/scenarios/01-give-ten-pounds.md) | `first-time-visitor` |

## Send Kit to the tea shop

With the sites running and [a model set up](../../docs/PROVIDERS.md), run this in another terminal:

```sh
dummyrun run --cast examples/highstreet/cast --persona keyboard-only-user --scenario buy-some-tea \
  --target examples/targets/highstreet-shop.json --out runs
```

On Azure OpenAI, add `--provider azure --model <deployment> --region <region>`.

The visitors in `cast/` are the ones from the [library](../../casts/library/README.md), except that they may press
the final button, because nothing here is real.

<details>
<summary>What the faults are</summary>

- The tea shop's Pay button is a `div` that only listens for a click, so the keyboard can't reach it.
- The clinic's help bar is fixed to the bottom of the screen. With large text it grows over Confirm booking.
- The rescue's form ticks a monthly gift for you, in small print under the button.

</details>

The people, the organisations and the phone number are made up. The number is from the range Ofcom keeps for
drama.
