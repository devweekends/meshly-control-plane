# Getting paid from Pakistan for pay-as-you-go cloud compute (checked 26 Dec 2026)

Scope: how a small Pakistan-based team can collect money from customers worldwide and in Pakistan for apps, VPSs and AI-agent sandboxes. Customers buy prepaid credits or are billed for usage. Also covered: the taxes and rules that apply, and how the team could later pay community machine owners. All policy pages below were opened on 26 Dec 2026 unless a different date is shown. "Search summary" means the wording came from a search index snippet, not from opening the page.

---

## 1. Merchants of record (MoR): will they take a compute/sandbox platform, bill usage and credits, and pay out to Pakistan?

### Takeaway
No MoR is a clean fit. **Polar** and **Creem** pay out to Pakistan and have usage/credit features. But Polar lists "VPN, VPS & VDS" as restricted and bans customer "balances" and marketplaces. Creem's Pakistan payouts carry a "may be restricted" flag. **Paddle** does not name hosting, but it bans "stored value, including … store credit" and marketplaces, and its usage billing is still a beta. **Dodo** bans hosting outright and does not onboard Pakistan. **Freemius** bans hosting as the main product. **Gumroad** bans monetizable credits. **Lemon Squeezy** is shutting down. Every MoR that was checked bans marketplace-style "sell for others / forward funds" models. So paying machine owners out of MoR revenue must not look like a revenue share passed through to third-party sellers.

### Cited Findings

**Paddle**
- Its AUP (page says "Last Updated 13 April 2026") prohibits "Virtual currency or stored value, including but not limited to store credit, gift cards, vouchers". It also prohibits "Any product or service that enables non-Paddle Sellers to sell products and services to customers" and "digital marketplaces", plus "Payment services, whether regulated or not (e.g., as a Payment Facilitator, Payment Services Provider" and "Money transfer services". "VPN and Proxies" is a restricted category. Hosting, servers, cloud, compute and VPS are not mentioned. — [Paddle AUP](https://www.paddle.com/help/start/intro-to-paddle/what-am-i-not-allowed-to-sell-on-paddle)
- Usage-based billing: "Usage-based billing is in early access (beta)". It works on sandbox accounts; "To use it in your live account, join the waitlist." — [Paddle UBB docs](https://developer.paddle.com/build/usage-based-billing); see also [Paddle changelog 2026](https://developer.paddle.com/changelog/2026/usage-based-billing-sandbox)
- Its model is meters (Sum only), allowances on prices, and top-ups. A top-up is "a one-time price with an allowance". Customers buy one "when they want more usage before their subscription renews, or without a subscription at all." — [Paddle UBB docs](https://developer.paddle.com/build/usage-based-billing)
- The balance counts usage units, not money: "Usage balances aren't the same as customer credit balances, which hold money from adjustments." — [Paddle UBB docs](https://developer.paddle.com/build/usage-based-billing)
- There is no automatic top-up and no stop at zero: "During early access (beta), Paddle never blocks usage or bills for overage." Also, "Paddle can't add one automatically when a balance runs low." A subscriber's top-up is charged to "the subscription's payment method", but only when the customer or the app starts the purchase. "Only automatically-collected subscriptions can include usage during early access (beta)." — [Paddle UBB docs](https://developer.paddle.com/build/usage-based-billing)
- Paying in arrears for usage: you can add one-time charges to a subscription and automatically collect them from the payment method on file. They can be billed immediately or on the next renewal. — [Paddle one-time charges](https://developer.paddle.com/build/subscriptions/bill-add-one-time-charge). A third-party blog reports that Paddle drops one-time charges set for the next period if the subscription is set to cancel. — [Phare blog](https://phare.io/blog/what-paddle-doesnt-tell-you-about-implementing-metered-billing/)
- Payouts are monthly. Transfers are issued on the 1st and usually complete between the 2nd and the 15th. The minimum payout threshold is $100 (adjustable up to $100,000), and smaller balances carry over (search summary). — [Paddle: when and how do I get paid](https://www.paddle.com/help/start/intro-to-paddle/when-and-how-do-i-get-paid)
- Paddle's help page on supported countries returned 404 on 26 Dec 2026. A search summary says Paddle works with software businesses anywhere except an unsupported list (Afghanistan, Cuba, Belarus and others). — [Paddle supported countries (search result)](https://www.paddle.com/help/start/intro-to-paddle/which-countries-are-supported-by-paddle)
- An earlier note (Dec 2026, not re-checked here) said Paddle charges 5% + 50¢ and pays out to Pakistan. — [founderpayouts guide](https://founderpayouts.com/guides/receive-international-payments-pakistan/)

**Polar**
- Its AUP has "Effective Date — October 1, 2026".
  - "VPN, VPS & VDS services" sits under "Restricted businesses that require closer review": "The following categories require a closer review and may not be accepted."
  - Prohibited: "Marketplaces. Selling others' products or services using Polar against an upfront payment or with an agreed upon revenue share". Also prohibited: "Any product or service that enables non-Polar Sellers to sell products and services to customers".
  - Also prohibited, under item 19 "Trading and Financial Services": "services facilitating transactions, investments, or balances for customers".
  - Acceptable products include "your site/service using our APIs to grant immediate access to digital assets or services".
  - "Polar reserves the right to refuse Services to sell any Product in its sole discretion."
  - Source: [Polar AUP](https://polar.sh/legal/acceptable-use-policy)
- Payouts: Pakistan is on the payout country list ("New Zealand, Pakistan, Philippines, Singapore…"). Polar pays through Stripe Connect Express, and "Stripe Payments doesn't need to be available in your country." — [Polar supported countries](https://polar.sh/docs/merchant-of-record/supported-countries)
- Payout fees: Stripe's fees are passed through at cost, 0.25% + $0.25 per payout, plus $2 per month while payouts are active. The minimum depends on the payout currency (search summary). — [Polar payouts](https://polar.sh/docs/features/finance/payouts); [Polar balance](https://polar.sh/docs/features/finance/balance)
- Fees: Starter is free with 5% + 50¢. Pro is $20/mo with 3.8% + 40¢. Growth is $100/mo with 3.6% + 35¢. Scale is $400/mo with 3.4% + 30¢. Cards issued outside the US add 1.5%. "Early Member" orgs created before 27 May 2026 pay 4% + 40¢ plus 0.5% on subscriptions. Fees are not returned on refunds, and the dispute fee is $15. — [Polar fees](https://polar.sh/docs/merchant-of-record/fees)
- Credits and usage: the Meter Credits benefit adds units to a customer's meter. Usage draws the credits down first, then overage is charged. Unused credits carry over. Polar does not stop usage when the balance hits zero, so your app must check the balance and block usage itself. One docs page calls usage billing alpha. — [Polar credits](https://polar.sh/docs/features/usage-based-billing/credits); [Polar UBB intro](https://polar.sh/docs/features/usage-based-billing/introduction)

**Creem**
- Fees: "3.9 percent plus 40 US cents" per successful transaction. There is no monthly or setup fee and "No international card fees". "Usage-based billing, credit wallets, custom meters" are listed as built in. Payouts go out on the 1st and 15th of each month, to a bank account or a USDC wallet. — [Creem pricing](https://www.creem.io/pricing)
- Pakistan is listed with a double asterisk: "Countries marked with a double asterisk (**) … may have restrictions that affect payouts". This can mean payouts only to personal accounts, or no business transfers. Bank transfer fee: 7 EUR/USD or 1%, whichever is higher. — [Creem supported countries](https://docs.creem.io/merchant-of-record/supported-countries)
- Prohibited goods include marketplaces that resell others' products, and NFT/crypto products. Creem's docs say nothing about hosting. The prohibited-products page returned 404 when opened on 26 Dec 2026, so this is from a search summary. — [Creem prohibited products](https://docs.creem.io/faq/prohibited-products)

**Dodo Payments**
- Item 23 prohibits "Hosting, servers, and infrastructure services". It says: "This includes VPN, VPS or dedicated servers, hosting plans, cloud compute credits, bandwidth reselling," and "any product that provides users with persistent infrastructure or server-level access." Item 30 bans marketplaces: "If you're selling on behalf of others, operating a multi-vendor platform, or taking funds and forwarding them elsewhere". Item 7 bans "anything involving stored value, lending, or managing funds." — [Dodo merchant acceptance](https://docs.dodopayments.com/miscellaneous/merchant-acceptance)
- Pakistan: "Pakistan is not on that list yet". Merchant accounts and payouts are offered only in supported countries (blog published 28 Mar 2026, modified 13 Jul 2026). — [Dodo blog](https://dodopayments.com/blogs/sell-software-from-pakistan)

**Freemius**
- Its AUP has an effective date of 19 Aug 2026. Section 3.1 excludes "hosting services where hosting itself is the principal product being sold". It also bans "marketplaces, reseller platforms, or similar arrangements through which Vendor uses Freemius to sell". — [Freemius AUP](https://freemius.com/terms/acceptable-use/)
- Pakistan is on the payout country list (methods: PayPal, Payoneer, wire, Wise; the page does not say which work in Pakistan). — [Freemius supported countries](https://freemius.com/help/documentation/selling-with-freemius/supported-countries.md)

**Gumroad** (prohibited list "Last revised: September 16, 2026")
- It bans "credits that can be monetized, re-sold or converted to physical or digital goods or services", "quasi-cash or stores of value", "subscriptions to AI services that are fulfilled outside of Gumroad", and "billing services (including, but not limited to, accepting payment for services rendered". — [Gumroad prohibited](https://gumroad.com/prohibited)

**Lemon Squeezy**
- New sign-ups stopped on 16 Nov 2026. Payment processing, including renewals, stops on 31 Mar 2027. Stripe is moving sellers to Stripe Managed Payments; migration tooling was slated for 2 Dec 2026. — [PricingSaaS diff 2026W48](https://pricingsaas.com/companies/lemonsqueezy/diffs/2026W48); [Checkoutpage blog](https://checkoutpage.com/blog/lemon-squeezy-shutting-down); [Freemius migration post](https://freemius.com/blog/lemon-squeezy-migration/)

**2Checkout / Verifone**
- Its docs say "All merchants can receive payouts from 2Checkout as long as their accounts are not in restricted mode". Wires take 2–5 business days, in USD/GBP/EUR. — [2Checkout payouts](https://docs.2checkout.com/get-started/getting-started/payouts)
- Its selling-restrictions page covers per-product country and BIN blocks only. It does not mention hosting or Pakistan. — [2Checkout selling restrictions](https://docs.2checkout.com/docs/2checkout/Documentation/03Billing-and-payments/Payment-operations/Selling-restrictions)
- A 2015 forum post claims 2Checkout stopped serving hosting providers (unverified). — [LowEndTalk](https://lowendtalk.com/discussion/comment/1213429). Shopify community threads report that Pakistani stores were not accepted (anecdotal). — [Shopify community](https://community.shopify.com/t/payment-gateway-pakistan/238788)

**PayPro Global**
- Payouts are processed on the 15th of each month. Options include a Payoneer prepaid card ($2 fee) and wire ($21 fee). The prohibited list exists but was not retrieved (search summary). — [PayPro Global FAQ](https://payproglobal.com/faq/)

**Newer entrants**
- Kelviq: an SEA-focused MoR with usage billing, credits, prepaid balances, top-ups and mass payouts. A third-party listing gives 3.5% + 40¢. Pakistani seller support was not found. — [Kelviq launch post](https://www.paritydeals.com/blog/introducing-kelviq/); [ToolWorthy](https://www.toolworthy.ai/tool/kelviq)
- dLocal "dMoRe" is an MoR for selling *into* emerging markets, announced 26 Aug 2026 (search summary only). — [under30ceo](https://www.under30ceo.com/merchant-of-record-emerging-markets/)
- Stripe Managed Payments needs a Stripe account. Stripe's availability page does not list Pakistan (third-party). — [Stripe Managed Payments](https://stripe.com/managed-payments); [lilachbullock](https://www.lilachbullock.com/stripe-in-pakistan/)

**Stripe Projects** (a sales channel, not an MoR)
- Priority provider categories include "Hosting (compute)" and "Sandboxes". To apply, email provider-request@stripe.com with the provider name, contacts, category, description and GitHub handles, and allow at least 2 business days. — [Stripe Projects provider intake](https://docs.stripe.com/projects/provider-intake)

### Inferences
- **Fees at a glance** (card sale, before payout costs):
  - Creem: 3.9% + 40¢.
  - Polar Starter: 5% + 50¢, plus 1.5% for non-US cards (so ~6.5% + 50¢ for most foreign buyers). Polar Pro is $20/mo and brings this to 3.8% + 40¢ (+1.5%).
  - Paddle: about 5% + 50¢ (earlier note).
  - For small top-ups, say $5, the fixed fee dominates: Creem $0.60 (12%), Polar Starter about $0.83 (16.5%). So a minimum top-up of $10–20 makes sense.
- **Credits must be usage units, not money.** Paddle bans "stored value … store credit". Polar bans customer "balances". Dodo and Gumroad ban credits outright. So sell top-ups as compute units (for example "100 compute-hours" or "credit units" spendable only on the platform), not as a wallet balance in dollars. Paddle's own top-ups and Polar's Meter Credits are built exactly this way: usage units on a meter. Creem advertises "credit wallets", so ask them how they classify those.
- **Stopping at zero is our job.** No MoR blocks usage when a balance runs out (Paddle: "never blocks usage", Polar: your app must check). Our own metering and cut-off logic stays the source of truth. The MoR only sells the units.
- **Automatic top-up is weak everywhere.** Paddle says it cannot top up automatically. The workaround is a subscription (even a $0 or base plan) plus app-started one-time charges on the saved card. Creem and Polar auto top-up was not confirmed.
- **Machine-owner payouts vs. marketplace bans.** All the MoRs ban "selling others' products", "taking funds and forwarding them elsewhere" (Dodo), or "an agreed upon revenue share" (Polar). The safer framing: the platform is the only seller of compute to the customer. Machine owners are the platform's suppliers, and their pay is not tied per sale to a customer payment. Even so, explain this model to the MoR and get approval in writing before launch.
- **VPS is the riskiest product line for MoRs.** Polar flags VPS/VDS. Dodo bans "server-level access". Freemius bans hosting as the main product. Positioning that leads with software (app platform, agent sandboxes as an API) is more likely to pass review than "rent a VPS". Still, describe everything honestly. A hidden VPS product found later risks frozen funds.

### Gaps
- FastSpring: no Pakistan seller or payout info and no hosting policy found. Ask them directly.
- PayPro Global and 2Checkout: whether they take Pakistani sellers in 2026, and how they classify hosting. Not found.
- Paddle: payout methods for Pakistan were not re-checked (its supported-countries page returned 404).
- Creem: whether Pakistani *business* bank accounts can receive payouts (the double-asterisk restriction), and how "credit wallets" fit with stored-value rules.
- Polar: whether prepaid meter credits count as prohibited "balances for customers". The wording is ambiguous; ask in writing.
- Gumroad payouts to Pakistan: not checked (Gumroad is ruled out anyway by its policy).

---

## 2. Local Pakistani options for Pakistani customers

### Takeaway
**Safepay** is the most developer-friendly local option, with published fees (cards 2.9% + Rs 30, international cards +0.3%, wallets 1.5%, Raast 1%). It has tokenization, subscriptions and a sandbox. But its docs say saved cards still need 3-D Secure on every payment, so silent auto top-ups are not documented. **Bank Alfalah's** gateway (Mastercard MPGS) explicitly supports charges without the cardholder present, with prior consent, and takes international cards. Bank onboarding is heavier. **Raast P2M** supports Request-to-Pay (RTP) and is free for payers. It is good for invoices and top-ups, but there is no public API. JazzCash and Easypaisa have no public tokenization or recurring docs.

### Cited Findings
- **Safepay fees** ([Safepay pricing](https://getsafepay.pk/pricing)):
  - Standard plan: "No setup fees, monthly fees, or hidden fees". Local cards (Visa, Mastercard, Amex): "2.9% + Rs 30". International cards: "+0.3%". Wallets: "1.5%". Raast: "1%".
  - "No Subscriptions-specific fees". Standard payouts free; Instant Payouts "1.5%". Disputes "Rs 3000".
  - Tokenization included, Visa/Mastercard only. Custom-pricing accounts pay Rs 5 per token.
  - Routing plan: "Rs 15,000" per month.
  - This revises the earlier note, which had Raast at 1.5%. It is now 1%.
- Safepay calls itself "a regulated PSO/PSP backed by Y Combinator and Stripe". It lists cards, JazzCash, Easypaisa, Raast and recurring payments. — [Safepay home](https://getsafepay.pk/)
- **Safepay tokenization:**
  - Cards can be saved in instrument mode (`mode: instrument`, `entry_mode: "raw"`) or during a payment (`do_card_on_file: true`), then reused with the `tms` entry mode.
  - "The customer completes 3D Secure authentication on every payment." The page does not say whether a merchant can charge a saved card with the customer absent.
  - Source: [Safepay tokenization implementation](https://safepay-docs.netlify.app/concepts/tokenization/implementation)
- Safepay "will require your PCI certificate before we can enable tokenization for this entry mode" (search summary). Sandbox testing is free. The PHP SDK shows webhook secrets set up in the dashboard. — [Safepay tokenization docs](https://safepay-docs.netlify.app/developers/tokenization/customer); [safepay-php](https://packagist.org/packages/getsafepay/safepay-php)
- Earlier note (not re-checked here): Safepay onboarding needs CNIC and NTN. — [remotebuilders](https://remotebuilders.io/payments/pakistan/)
- **Bank Alfalah's gateway:**
  - It runs on Mastercard Payment Gateway Services (MPGS). Its "one time token issuance" is useful for recurring payments.
  - Recurring card charges can run without the cardholder present, with prior consent.
  - It accepts local and international cards, with 3-D Secure, tokenization and recurring billing.
  - Source: [Bank Alfalah online payment gateway](https://www.bankalfalah.com/personal-banking/cards/alfalah-cards-acceptance-solutions/online-payment-gateway); [Bank Alfalah e-commerce](https://bankalfalah.com/digital-banking/ecommerce/)
- **HBL's gateway** accepts Visa, Mastercard, UnionPay and PayPak. "All card based transactions are 3D secured". Currencies are USD, EUR, GBP, AED and PKR. A Magento plugin lists subscriptions and tokenization. — [HBL IPG FAQs](https://www.hbl.com/assets/documents/HBL_IPG_FAQs.pdf); [HBL Magento module](https://commercemarketplace.adobe.com/hbl-module-hbl-payment-gateway.html)
- **Raast P2M:**
  - Launched in Dec 2023. Merchants can take payments by QR, Raast alias, IBAN and Request to Pay, in "Now" (short expiry) and "Later" (long expiry) forms.
  - Customers cannot be charged. Providers may charge merchants a "reasonable" fee and are encouraged to waive it at first.
  - Source: [SBP PSPOD circular 04/2023](https://www.sbp.org.pk/circulars/pspod-circular-no-04-of-2023); [SBP press release 6 Dec 2023](https://www.sbp.org.pk/press/2023/Pr-06-Dec-2023.pdf)
- Bank Alfalah merchants can send RTPs from its business app, with T+1 settlement. — [Bank Alfalah Raast P2M](https://bankalfalah.com/business-banking/retail-payment-solution/raast-p2m-qr/)
- **Easypaisa's gateway** is open to "any business/entity having a live website or mobile app". Settlement to an Easypaisa account is "Daily & Instant" (search summary). dLocal's Pakistan docs list "Easypaisa Wallet recurring" and "JazzCash Wallet recurring", but dLocal serves foreign merchants. A developer guide advises using an invoice and pay-link flow unless the contract explicitly confirms autopay. — [Easypaisa](https://easypaisa.com.pk/?p=16718); [dLocal Pakistan](https://docs.dlocal.com/docs/pakistan.md); [pakistan-payments-stack](https://raw.githubusercontent.com/sickn33/antigravity-awesome-skills/main/skills/pakistan-payments-stack/SKILL.md)
- **PayFast (APPS):** a third-party blog says it is a homegrown Pakistani gateway, launched in 2018 and commercially approved by SBP in 2021. Most "PayFast" API docs online belong to a different South African company. — [XStak blog](https://www.xstak.com/blog/payfast-alternative)
- **Paymob** entered Pakistan in 2022 through NIFT ePay and Bank Alfalah. Its WooCommerce plugin lists cards, Easypaisa, JazzCash and card tokenization (undated). Its 2026 status is unconfirmed. — [ProPakistani](https://propakistani.pk/2022/06/28/paymob-and-nift-sign-agreement-to-securely-enable-digital-payments-in-pakistan/); [Dawn](https://www.dawn.com/news/1685763); [WooCommerce Paymob](https://woocommerce.com/pl/products/paymob/)

### Inferences
- **Fit with prepaid credits.** Pakistani customers can buy fixed top-up packs (for example Rs 1,000 / 5,000 / 20,000) through Safepay checkout or payment links. Wallets cost 1.5% and Raast 1%, cheaper than cards. Raast RTP suits "your balance is low, tap to pay" messages. Since each saved-card payment needs 3-D Secure, plan on customer-started top-ups and low-balance alerts, not silent auto-charging.
- **For organizations** that want automatic monthly billing of usage, Bank Alfalah MPGS is the documented route for merchant-initiated charges. Expect a full bank merchant onboarding (company documents, KYC).
- International cards through Safepay cost only +0.3%. Safepay could also be a fallback for foreign customers, but it gives no MoR tax handling abroad.

### Gaps
- Kuickpay, NayaPay business, SadaPay business, Meezan's gateway, and the 1LINK/1Bill invoice route: not researched in this pass.
- APPS/PayFast Pakistan fees, API, tokenization and webhooks: no official docs found.
- JazzCash and Easypaisa tokenization or recurring APIs: no official docs found.
- Safepay: whether merchant-initiated (customer-absent) charges are allowed, and its settlement time. Neither is stated publicly.
- Onboarding needs (sole proprietor vs. SECP company, NTN, bank account) for each provider were not re-checked this session.

---

## 3. The US LLC route (Stripe Atlas, Firstbase, doola) for Pakistani founders

### Takeaway
A US LLC can unlock Stripe, but banking is the hard part. **Mercury explicitly will not open accounts for founders living in Pakistan** (checked 26 Dec 2026). Relay and Wise reportedly also refuse or limit Pakistani residents. Stripe says Atlas works "no matter which country you're based in". But Atlas does not guarantee that Stripe approves payments, and there is no official Stripe statement on Pakistani residents. The ongoing costs include the Form 5472 filing ($25,000 penalty if missed) and US state sales tax on SaaS in ~22–24 states (IaaS mostly untaxed). Without an MoR, the team must also handle VAT/GST abroad itself.

### Cited Findings
- **Mercury's help centre:** "we're unable to open accounts for founders who live in — or businesses that operate or do business in — any of the countries and regions listed below. This is based on your country of residence, not your citizenship". Pakistan is under "Prohibited countries", along with Bangladesh, Nigeria, the Philippines and others. — [Mercury prohibited countries](https://support.mercury.com/hc/en-us/articles/28771710754580) (opened 26 Dec 2026; the older article ID 35628854440468 now returns 404). ProPakistani reported the block in July 2024. — [ProPakistani](https://propakistani.pk/2024/07/24/us-based-mercury-bank-blocks-services-for-pakistanis-due-to-fraud/amp/)
- A 2026 guide says Relay's prohibited list includes Pakistan and that Wise does not give USD account details to Pakistan addresses (third-party, unverified). — [Globalsolo](https://www.globalsolo.global/blog/us-bank-account-pakistani-founder-restricted-jurisdiction-2026)
- Stripe says that "no matter which country you're based in, you can use Atlas to easily incorporate a US company, set up a US bank account, and activate payments with Stripe". — [Stripe global](https://stripe.com/en-cz/global). Atlas incorporations came from 169 countries in 2025. — [Stripe Atlas 2025 review](https://stripe.com/th/blog/stripe-atlas-startups-in-2025-year-in-review)
- A third-party 2026 post says Pakistan is not on Stripe's availability list, and that "Atlas doesn't guarantee payment approval". It puts Atlas at about $500. — [lilachbullock](https://www.lilachbullock.com/stripe-in-pakistan/); [Globalsolo LLC guide](https://www.globalsolo.global/blog/us-llc-formation-pakistani-resident-complete-guide-2026)
- **Form 5472.** A foreign-owned single-member LLC must file it with a pro forma Form 1120. The penalty is $25,000 per form per year under IRC §6038A, with continuation penalties after an IRS notice and no cap (secondary sources). — [CPA Practice Advisor, 17 Nov 2026](https://www.cpapracticeadvisor.com/2026/11/17/form-5472-instructions-what-the-irs-requires-vs-what-actually-happens/194069/); [CPA Practice Advisor, 5 Aug 2026](https://www.cpapracticeadvisor.com/2026/08/05/protecting-non-resident-clients-from-the-25000-irs-form-5472-trap/188016/)
- **US sales tax:**
  - SaaS is taxed in 24 states + DC (TaxCloud, Oct 2026), or 22 states + DC (Kintsugi, Sep 2026). California and Colorado start taxing SaaS on 1 Jan 2027. — [TaxCloud](https://taxcloud.com/blog/saas-sales-tax-by-state/); [Kintsugi](https://trykintsugi.com/blog/sales-tax-on-saas.md)
  - Most states that have ruled treat IaaS and PaaS as non-taxable when nothing tangible is transferred (e.g., Tennessee's 2014 ruling).
  - About 80 bills in 22 states addressed digital taxation in 2026. — [BDO](https://www.bdo.global/en-gb/insights/tax/indirect-tax/united-states-expansion-of-sales-tax-to-digital-products-what-businesses-should-do-before-2027)
  - Collection is required only where there is physical or economic nexus (Wayfair). — [TaxCloud](https://taxcloud.com/blog/saas-sales-tax-by-state/)

### Inferences
- For a team living in Pakistan, the LLC route trades MoR fees (about 4–6.5%) for Stripe's lower fees. In exchange it adds tax work: 5472/1120 every year, sales tax tracking, and EU/UK VAT if selling directly. It also brings banking risk (no Mercury) and the risk that Stripe freezes the account. Mercury's line "businesses that … do business in" a listed country is a warning even for a US LLC that sells to Pakistanis.
- It becomes worth doing once revenue is meaningful, or if a founder or partner lives in a country banks support. It is not the first step.

### Gaps
- Stripe's own Atlas or US-account policy for founders who live in Pakistan: no official page found.
- Firstbase and doola 2026 prices and Pakistan eligibility: not checked.
- Relay and Wise claims: not checked against their own pages.
- Whether a US LLC owned and run from Pakistan creates a Pakistani permanent establishment or tax-residence issue: needs a tax adviser.

---

## 4. Taxes and rules in Pakistan

### Takeaway
Export income from IT services is taxed at a **0.25% final rate through tax year 2029, but only for PSEB-registered exporters** (1% otherwise), per FBR's rate card updated for the Finance Act 2026. Exporters can keep **50% of export proceeds or USD 5,000 a month (whichever is higher)** in a special foreign-currency account (ESFCA). Local sales are hit by provincial sales tax on services (15–16%; Sindh taxes web hosting and cloud) and by a **1% income-tax withholding by payment intermediaries** on online sales. Prepaid credits spendable only on the platform look like SBP's "closed loop" prepaid category. That is a good sign, but it is not a legal opinion.

### Cited Findings
- **FBR withholding rate card** ("UPDATED UP TO JUNE 30, 2026 AS PER FINANCE ACT, 2026") — [FBR rate card TY2027](https://download1.fbr.gov.pk/Docs/202681113864992WithholdingTaxRatesCard2027.pdf):
  - Section 154A, export of services: "Export proceeds for tax years 2024 up to tax year 2029 — Computer software or IT services or IT enabled services by persons registered with the Pakistan Software Export Board": 0.25%. "Any other case": 1.00%.
  - Section 153(1)(b) services: "IT & IT enabled services as defined in section 2": 4% (active taxpayer list, ATL) / 8% (non-ATL). Independent professional services, including "software engineers or developers, working independently": 15% / 30%.
  - Section 153(2A), "Payment for digitally ordered goods or digitally ordered services through e-commerce platforms including websites": through digital means or banking channels by a payment intermediary, 1% of the gross amount (ATL) / 2% (non-ATL). Cash on delivery: 2% / 4%. This is my reading of a misaligned table; confirm it.
- The Finance Act 2026 passed the National Assembly on 26 Jun 2026 and was enacted on 27 Jun 2026. — [KPMG brief of Finance Act 2026](https://assets.kpmg.com/content/dam/kpmgsites/pk/pdf/2026/07/A%20Brief%20of%20Finance%20Act%202026.pdf.coredownload.inline.pdf). News reports on the extension to June 2029: — [Daily Pakistan, 12 Jun 2026](https://en.dailypakistan.com.pk/12-Jun-2026/budget-2026-27-govt-extends-tax-relief-for-it-sector-freelancers-and-digital-exporters); [Business Recorder](https://www.brecorder.com/news/amp/40425251)
- **ESFCA retention:** "IT Companies and Freelancers shall be allowed to retain USD 5,000/- (or equivalent) per month or 50% of the export proceeds, whichever is higher, in their ESFCAs" (search summary of the SBP annex). — [SBP FECL6 annex 2026](https://www.sbp.org.pk/epd/2026/FECL6-Annexure.pdf). SBP raised the limit from 35% to 50% in Oct 2023. — [SBP press release 23 Oct 2023](https://www.sbp.org.pk/press/2023/Pr-23-Oct-2023-1.pdf). ESFCA funds can pay current-account items abroad but cannot be moved to other FCY or FE-25 accounts. — [Express Tribune](https://tribune.com.pk/story/2457508/entertainment)
- **Provincial sales tax on services** is levied "at rates ranging from 15% to 16%", with reduced rates for some services. — [PwC Pakistan other taxes (reviewed 24 Aug 2026)](https://taxsummaries.pwc.com/Pakistan/Corporate/Other-taxes)
- **Sindh** brought web hosting and cloud services into its sales tax net by amending its Sales Tax on Services Act in 2021. — [PkRevenue](https://pkrevenue.com/sindh-brings-web-hosting-cloud-services-under-tax-net/)
  - SRB's 2023 rules put IT services (tariff heading 9815.6000) at 13%. — [EY tax alert 2023](https://www.ey.com/en_gl/technical/tax-alerts/pakistan---sindh-issues-rules-for-collecting-sales-tax-on-it-and)
  - Sindh's standard rate rose from 13% to 15% in 2024. — [EY 2024](https://www.ey.com/en_gl/technical/tax-alerts/2024-1353-pakistan-adopts-changes-to-provincial-sales-tax-laws)
- **Punjab Finance Act 2026** raised several 5% reduced rates to 8% (hotels, restaurants, rent-a-car, accountants and others). The standard rate stays 16% where conditions are not met. The KPMG brief lists no IT-specific change. **KP's Finance Act 2026** added a 5% rate for platforms trading virtual and digital assets. — [KPMG Brief of Provincial Tax Laws 2026](https://assets.kpmg.com/content/dam/kpmgsites/pk/pdf/2026/07/A-Brief-of-Provincial-Tax-Laws-2026.pdf.coredownload.inline.pdf)
- The **Digital Presence Proceeds Tax** (5% on foreign digital vendors, Finance Act 2025) "has been rendered inapplicable" by SRO 1366(I)/2025 of 30 Jul 2025. — [PwC Pakistan](https://taxsummaries.pwc.com/Pakistan/Corporate/Other-taxes)
- **E-money rules:**
  - SBP revised its Regulations for Electronic Money Institutions on 21 Jun 2023, under the Payment Systems and Electronic Fund Transfers Act 2007. — [SBP PSPOD circular 03/2023](https://www.sbp.org.pk/circulars/pspod-circular-no-03-of-2023); [SBP press release 21 Jun 2023](https://www.sbp.org.pk/press/2023/Pr-21-Jun-2023-1.pdf)
  - SBP's glossary defines a "Closed loop Prepaid Card" as one that is "issued by a merchant … card program sponsor or a service provider", is "acceptable at the issuing merchant/service provider's sites only", and does "not necessarily collect the identity (CNIC)". It defines an EMI as "an undertaking that issues means of payment in the form of Electronic Money and is duly authorized to do so". — [SBP glossary (payment systems)](https://www.sbp.org.pk/glossary/payment-systems) (downloaded 26 Dec 2026)
  - SBP's 2016 prepaid card rules govern open-loop bank cards and "are not applicable on Closed Loop Cards" (search summary). — [SBP 2016 circular annex](https://www.sbp.org.pk/psd/2016/C4-Anexx-A.pdf)

### Inferences
- **Register with PSEB before revenue arrives.** Bring export proceeds home through banks (an MoR payout into a Pakistani bank). Otherwise the rate is 1%, not 0.25%. Whether "cloud compute / VPS rental" counts as "IT services … as defined in section 2" decides the 0.25% rate. That needs an adviser's confirmation (see Gaps).
- **Local sales cost more than exports.** On top of fees, expect 1% income-tax withholding by Safepay or a bank under section 153(2A), and provincial sales tax of about 15–16% on the service, owed to the province where the business is registered. Domestic prices should probably be quoted tax-inclusive.
- **Credits and e-money.** Credits that are (a) spendable only on the platform's own services, (b) not cashable, (c) not transferable between users, and (d) never spent directly with machine owners stay closest to SBP's "closed loop" category. If customers' credits became payable to third-party owners, the scheme would look open-loop or like payment aggregation, which needs SBP licensing. Get a lawyer's view before launch.
- **USDC payouts.** Creem's USDC payout option should be avoided for export proceeds. Taking proceeds in crypto would likely break the banking-channel route that the 0.25% rate and the ESFCA rules assume, and would hit the PVARA rules (see question 5).

### Gaps
- Whether the section 2 definitions of "IT services" and "IT enabled services" include cloud compute, VPS rental or sandbox hosting. Not verified; ask a tax adviser. The answer drives the 0.25% vs 1% rate and the provincial rate.
- Whether provincial sales tax exempts or zero-rates services exported to foreign customers (PRA, SRB, ICT, KPRA): not confirmed.
- The current exact rates for IT services in PRA, ICT and KPRA, and SRB's current IT rate (13% reduced vs 15%): not confirmed.
- PSEB registration steps, cost and timeline: not researched.
- The full text of SBP's definition of "electronic money", and any exclusion for limited networks: the PDF could not be retrieved.
- Pakistani consumer refund rules for digital services (provincial consumer protection acts): not researched.
- Whether income from MoR payouts counts as "export proceeds" when the MoR, not the end customer, is the payer: ask the bank and an adviser about the paperwork (PRC/e-form) needed.

---

## 5. Paying community machine owners later

### Takeaway
Do it in stages. First pay owners in **platform credits** (no cash, no payout licences). Then pay cash through a licensed intermediary: **Payoneer** for owners abroad and in Pakistan, and **bank IBFT or Raast bulk payments** for local owners. Collect CNIC/NTN and withhold tax where Pakistani law requires it. **Stablecoin payouts need prior PVARA approval** under the Virtual Assets Act 2026, so avoid them. Peers keep host payouts simple: Vast.ai pays through Wise or PayPal with a $20 minimum and no withholding. Salad pays in a redeemable balance. RunPod has closed its community host program.

### Cited Findings
- **Vast.ai:**
  - Hosts are paid via Wise and PayPal; one page version also lists Stripe. There is no direct bank, ACH, wire or SWIFT.
  - Invoices need a $20 balance, and smaller balances roll forward.
  - Vast.ai does not withhold tax. US hosts paid through Wise file a W-9 and get a 1099. Non-US hosts get no tax documents.
  - Source: [Vast.ai host payment](https://docs.vast.ai/host/payment); [Vast.ai guide to taxes](https://docs.vast.ai/host/guide-to-taxes)
- **SaladCloud** pays in a "Salad Balance" redeemable for PayPal cash, gift cards, games and subscriptions in its storefront (third-party guide). Trustpilot reviews report mixed payout experiences. — [unanswered.io](https://unanswered.io/guide/what-is-salad-gpu-computing-earn-money); [Trustpilot](https://nz.trustpilot.com/review/salad.com)
- **RunPod's** Community Cloud host program is closed to new participants. — [RunPod hosting docs](https://docs.runpod.io/hosting). A third-party site claims a 93% host share and weekly USD payouts via Stripe Connect with a $50 minimum (unverified). — [MiningBoard](https://miningboard.com/rental-markets/run-pod)
- **Payoneer:**
  - Its Pakistan guide says businesses can pay contractors and freelancers into Payoneer accounts or local banks.
  - Its conversion fee is 1.2%–4% by its own guide; Wise's guide says up to 2%.
  - HBL and Meezan partnerships allow PKR withdrawals.
  - Source: [Payoneer mass payouts Pakistan](https://www.payoneer.com/resources/country-guides/mass-payouts-for-businesses-in-pakistan/); [Wise on Payoneer Pakistan](https://wise.com/pk/blog/payoneer-pakistan); [Payoneer–HBL](https://www.payoneer.com/resources/business/payoneer-partners-with-hbl-bank-to-enable-real-time-withdrawals-for-pakistani-customers/); [Payoneer–Meezan](https://www.payoneer.com/resources/payoneer-and-meezan-bank-transform-international-payment-withdrawals-in-pakistan-with-new-partnership/)
- **Raast Bulk Payments** is the Raast module for "large-scale disbursements for organizations". Its first use was CDC dividends; government payments and payroll are also use cases. — [SBP Raast bulk payments](https://www.sbp.org.pk/raast/bulk-payments). It went live in Jan 2021. — [Wikipedia: Raast](https://en.wikipedia.org/wiki/Raast)
- **Wallet payouts.** Easypaisa and JazzCash market bulk or salary disbursements to businesses (comparison pages). dLocal's API supports payouts to JazzCash and Easypaisa wallets, but dLocal serves foreign senders. — [WorldFirst](https://www.worldfirst.com/sasia/blog/business-banking-insights/top-payment-companies-south-asia/); [dLocal Pakistan payouts](https://docs.dlocal.com/docs/pakistan-payouts)
- **Airwallex** supports PKR payouts "only … for individual beneficiaries". It would need an Airwallex account in a supported country. — [Airwallex Pakistan](https://www.airwallex.com/docs/payouts/payout-network/pakistan)
- **Tax withholding on payments to Pakistani residents** under section 153(1)(b): IT and IT-enabled services 4% (ATL) / 8% (non-ATL); independent professionals 15% / 30%. — [FBR rate card TY2027](https://download1.fbr.gov.pk/Docs/202681113864992WithholdingTaxRatesCard2027.pdf). The same card lists section 152 rates on payments to non-residents (for example sub-section (1A) 7%, (1AA) 5%, (1AAA) 10%, (1BA) 20%) without naming the service categories. — [FBR rate card TY2027](https://download1.fbr.gov.pk/Docs/202681113864992WithholdingTaxRatesCard2027.pdf)
- **Stablecoins:**
  - Parliament passed the Virtual Assets Act, effective 5 Mar 2026. It has 11 licence categories, including stablecoin issuance. Firms already operating had to apply for a No Objection Certificate by 5 Sep 2026. — [The Block](https://www.theblock.co/news/regulation/2026-03-06-pakistan-parliament-passes-virtual-assets-act-formalizing-crypto-regulatory-authority-392665); [Decrypt](https://decrypt.co/376318)
  - On 27 Apr 2026, PVARA said any virtual-asset pilot, partnership or stablecoin use case needs prior authorization before it is announced or carried out. — [Profit](https://profit.pakistantoday.com.pk/2026/04/27/pvara-makes-prior-approval-mandatory-for-all-virtual-asset-pilots-and-partnerships)
  - PVARA opened sandbox applications for asset-referenced tokens in March 2026. — [Dawn](https://www.dawn.com/news/1982906)
- Every MoR checked bans forwarding customer funds to third parties or marketplace revenue sharing (see question 1). — [Polar AUP](https://polar.sh/legal/acceptable-use-policy); [Dodo merchant acceptance](https://docs.dodopayments.com/miscellaneous/merchant-acceptance); [Paddle AUP](https://www.paddle.com/help/start/intro-to-paddle/what-am-i-not-allowed-to-sell-on-paddle)

### Inferences
- **Stage 1 (now):** owners earn credits they can spend on the platform's own services, as the platform already plans. Nothing leaves the platform, so there are no payout, KYC or e-money issues. This mirrors Salad's balance model.
- **Stage 2 (cash, small scale):** once a month, pay owners above a minimum (Vast.ai uses $20). Pakistani owners get paid by bank IBFT or Raast from the company's PKR account, with CNIC/NTN collected and section 153 withholding applied if the platform is a withholding agent. Foreign owners get paid by Payoneer, possibly funded from ESFCA balances, which may be used for current-account payments abroad. Treat each payment as a purchase of compute capacity from a supplier under a written supplier agreement, not as a share of a customer's payment. That keeps the MoR "marketplace" ban and SBP aggregation rules at a distance.
- **Stage 3 (scale):** a bank or PSP disbursement API (Raast Bulk via a bank, or a wallet bulk-disbursement product), automated statements, and tax certificates for owners.
- **Avoid paying in USDC or other crypto** until PVARA rules and a licence or partner are clear.

### Gaps
- Which category machine owners' income falls into for withholding (IT service? rent of equipment? "other services"?), and whether the platform is a "prescribed person" required to withhold. Needs a tax adviser.
- Outward remittance rules and tax on paying foreign owners (section 152 category, treaty relief, SBP documentation). Needs a bank and an adviser.
- KYC/AML duties under Pakistan's AML Act for a platform paying many individuals: not researched.
- Safepay's disbursement or payout-to-third-party product (if any), and the APIs, limits and fees for JazzCash/Easypaisa bulk payouts: not found.
- Whether SBP's 2018 ban on banks dealing in crypto has been formally lifted alongside PVARA: not checked.

---

## 6. Recommended path (international and Pakistani customers), trade-offs, costs, and what to ask in writing

### Takeaway
Run two tracks. **Track A, international:** apply to **Creem and Polar in parallel** (keep Paddle as the third option). Sell compute as usage-unit top-ups and plans, keep our own metering and zero-balance cut-off, and get written approval for VPS and sandboxes before launch. **Track B, Pakistan:** **Safepay** for top-ups by card, wallet and Raast, plus **Bank Alfalah MPGS** later for organizations that want automatic monthly billing. Register with **PSEB**, and with the provincial tax authority for local sales. Pay machine owners in credits first, cash later through banks and Payoneer. Leave the US LLC and Stripe for later.

### Cited Findings
- **Polar:** pays out to Pakistan via Stripe Connect Express. It flags "VPN, VPS & VDS services" for closer review and bans "balances for customers" and marketplaces. Starter costs 5% + 50¢ plus 1.5% for non-US cards; Pro is $20/mo at 3.8% + 40¢. — [Polar supported countries](https://polar.sh/docs/merchant-of-record/supported-countries); [Polar AUP](https://polar.sh/legal/acceptable-use-policy); [Polar fees](https://polar.sh/docs/merchant-of-record/fees)
- **Creem:** 3.9% + 40¢. It advertises usage billing and "credit wallets". Pakistan payouts are flagged "may have restrictions". The bank payout fee is 7 USD/EUR or 1%. Payouts go out on the 1st and 15th. — [Creem pricing](https://www.creem.io/pricing); [Creem supported countries](https://docs.creem.io/merchant-of-record/supported-countries)
- **Paddle:** bans "stored value … store credit" and marketplaces. Its usage billing is beta and has no auto top-up. Payouts are monthly with a $100 minimum. — [Paddle AUP](https://www.paddle.com/help/start/intro-to-paddle/what-am-i-not-allowed-to-sell-on-paddle); [Paddle UBB](https://developer.paddle.com/build/usage-based-billing); [Paddle payouts](https://www.paddle.com/help/start/intro-to-paddle/when-and-how-do-i-get-paid)
- **Ruled out:** Dodo (bans hosting and "cloud compute credits", and does not onboard Pakistan), Freemius (hosting as main product), Gumroad (monetizable credits), Lemon Squeezy (closed). — [Dodo](https://docs.dodopayments.com/miscellaneous/merchant-acceptance); [Freemius AUP](https://freemius.com/terms/acceptable-use/); [Gumroad](https://gumroad.com/prohibited); [PricingSaaS](https://pricingsaas.com/companies/lemonsqueezy/diffs/2026W48)
- **Safepay:** cards 2.9% + Rs 30 (international +0.3%), wallets 1.5%, Raast 1%, no subscription fees, tokenization (3-D Secure on every payment). — [Safepay pricing](https://getsafepay.pk/pricing); [Safepay tokenization](https://safepay-docs.netlify.app/concepts/tokenization/implementation)
- **Bank Alfalah MPGS:** recurring charges without the cardholder present (with consent), international cards. — [Bank Alfalah gateway](https://www.bankalfalah.com/personal-banking/cards/alfalah-cards-acceptance-solutions/online-payment-gateway)
- **Tax:** 0.25% final tax on IT exports for PSEB-registered exporters through TY2029; 1% otherwise. Payment intermediaries withhold 1% on online sales. — [FBR rate card TY2027](https://download1.fbr.gov.pk/Docs/202681113864992WithholdingTaxRatesCard2027.pdf)
- **US route:** Mercury bans founders living in Pakistan; Form 5472 penalty is $25,000. — [Mercury](https://support.mercury.com/hc/en-us/articles/28771710754580); [CPA Practice Advisor](https://www.cpapracticeadvisor.com/2026/11/17/form-5472-instructions-what-the-irs-requires-vs-what-actually-happens/194069/)
- **Stripe Projects** wants "Hosting (compute)" and "Sandboxes" providers; apply at provider-request@stripe.com. — [Stripe Projects intake](https://docs.stripe.com/projects/provider-intake)

### Inferences

**Track A: international customers (MoR)**
1. **What to sell:** (i) monthly plans (org cloud licence, dev plans), each with a usage allowance, and (ii) one-time **top-up packs denominated in compute units** (e.g., "$20 = 2,000 units"). Units are spendable only on the platform, never cashable, and never transferable. They are not a dollar wallet. Usage is metered and enforced by our own system, which stops workloads at zero (no MoR does this for us). The MoR's own meter or credit feature (Polar Meter Credits, Paddle top-ups, Creem credit wallets) can mirror our balance, or we can sell top-ups as plain one-time products.
2. **Who first:** Creem has the lowest fee (3.9% + 40¢, no foreign-card surcharge) and does not name hosting as banned. Polar has the clearest Pakistan payout path (Stripe Connect Express), but VPS/VDS is "restricted". Apply to both, describe all three products honestly, and go live with whichever approves in writing. Keep Paddle as the third option, but note its "store credit" ban, its beta usage billing, and its $100 monthly payout minimum.
3. **Costs on a $20 top-up:** Creem about $1.18 (5.9%). Polar Starter, non-US card, about $1.80 (9%). Polar Pro, non-US card, about $1.46 (7.3%) plus $20/mo. Then add payout fees (Creem 1% or $7 minimum per payout; Polar 0.25% + $0.25 per payout plus $2/mo). Then add bank FX spread.
4. **Auto top-up:** with these MoRs, assume no silent auto top-up at first. Use low-balance emails and in-app prompts. With Paddle, an app-started one-time charge on a subscription's saved card is the closest equivalent.

**Track B: Pakistani customers**
1. Safepay checkout and payment links for top-up packs in PKR. Push Raast (1%) and wallets (1.5%) over cards (2.9% + Rs 30). Use Raast RTP for invoices to organizations.
2. For organizations wanting automatic monthly billing: Bank Alfalah MPGS merchant account (tokenized, merchant-initiated charges with consent).
3. Register NTN, PSEB and the provincial sales tax authority. Price PKR plans tax-inclusive, and plan for 1% income-tax withholding by the payment provider.

**Machine owners:** credits now. Cash later through bank IBFT/Raast (local) and Payoneer (foreign) under supplier agreements, with KYC and withholding. No crypto.

**Later:** a US LLC with Stripe (and the Stripe Projects listing), once revenue justifies the yearly compliance and a bank is willing (not Mercury).

**What to ask each provider in writing (get answers in email before building):**
- **All MoRs:**
  1. Will you approve a multi-tenant cloud that sells app hosting, VPS (root access) and AI-agent sandbox microVMs? Will VPS be reviewed under "VPN/VPS/VDS"?
  2. Are prepaid top-ups denominated in compute units, non-refundable to cash and non-transferable, acceptable? Or do they count as "stored value/store credit/balances"?
  3. Our compute runs partly on machines owned by community members, whom we pay separately as suppliers, not per sale. Does that make us a "marketplace" under your policy?
  4. Payouts to a Pakistani *business* bank account in USD: method, currency, minimum, timing, fees, and whether payout paperwork satisfies SBP export-proceeds rules (PRC/e-form).
  5. Can you charge a customer's saved card off-session for usage or top-ups, and invoice organizations monthly in arrears?
  6. Do you handle refunds and chargebacks, and what reserve or rolling hold do you apply to new sellers?
- **Creem only:** what the double-asterisk restriction on Pakistan means in practice (personal account only?), and how "credit wallets" are treated under your prohibited list.
- **Polar only:** whether Meter Credits bought in advance fall under the prohibited "balances for customers" item; and what review VPS/VDS requires.
- **Paddle only:** when usage billing goes live for our account; whether usage-unit top-ups (not money) are fine under the "stored value" ban; and payout methods for Pakistan.
- **Safepay:** merchant-initiated (customer-absent) charges on saved cards for auto top-up; settlement time; onboarding as sole proprietor vs. company; refund handling; whether you withhold section 153(2A) tax and issue certificates; whether you offer bulk payouts to third parties (for machine owners).
- **Bank Alfalah / HBL:** MPGS tokenization and recurring merchant-initiated charges; international card acceptance and settlement currency; fees, setup and minimums; documents required.
- **Tax adviser:** whether cloud compute/VPS/sandbox hosting counts as "IT services" for the 0.25% PSEB rate and for provincial sales tax; whether exports to foreign customers are exempt from provincial tax; withholding on machine-owner payouts; and whether MoR payouts count as export proceeds.
- **Lawyer:** whether closed-loop prepaid compute units need an SBP EMI licence; and whether paying owners could be treated as payment aggregation.

### Gaps
- No provider's answers to these questions exist yet. Every MoR decision depends on written approval, because the policies give each MoR full discretion (e.g., Polar: "reserves the right to refuse … in its sole discretion").
- The cost figures above use list prices; reserves, FX spreads and chargeback costs were not measured.
- The tax treatment of cloud compute under Pakistan's "IT services" definition, the provincial export exemption, and the e-money question all need professional advice before launch.
