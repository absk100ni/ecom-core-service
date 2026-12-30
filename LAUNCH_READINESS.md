# LucubraElec — Launch Readiness Checklist

Everything the code is finished for but that only you can do: enter real values
in Railway and Vercel, register webhooks and origins with providers, and run one
real rehearsal. Work top to bottom and tick each box. Where a box says
"startup fails", the backend refuses to boot in production until it is set, so
you will not get a half-working site.

How to get each credential is in `GO_LIVE_GUIDE.md`. This file is only the
"what goes where" list, taken from `internal/config/config.go`,
`internal/config/validation.go`, and the three `.env.example` files.

---

## 1. Railway — backend variables

Service: `ecom-core-service`. Set these under Variables, then redeploy.

### 1a. Required — startup fails without them

| Variable | Value | Done |
|---|---|---|
| `ENVIRONMENT` | `production` | [ ] |
| `BIND_HOST` | `0.0.0.0` (Railway proxies; must be set explicitly) | [ ] |
| `PORT` | Railway's `$PORT` (usually auto) | [ ] |
| `MONGO_URI` | Atlas `mongodb+srv://…` **replica set**. Standalone Mongo is rejected: checkout and returns use transactions. | [ ] |
| `MONGO_DB` | `ecom` (or your Atlas database name) | [ ] |
| `JWT_SECRET` | 32+ random chars. Generate: `openssl rand -base64 48` | [ ] |
| `GUEST_TOKEN_SECRET` | 32+ random chars, **different** from `JWT_SECRET` | [ ] |
| `CORS_ORIGINS` | Exact HTTPS origins, comma-separated, no spaces, no `*`. Example: `https://lucubraelec.in,https://www.lucubraelec.in,https://admin.lucubraelec.in` | [ ] |
| `GOOGLE_CLIENT_ID` | From Google Cloud Console (same value as storefront `VITE_GOOGLE_CLIENT_ID`) | [ ] |
| `PAYMENT_GATEWAY` | `razorpay` (Stripe/Cashfree are blocked in production) | [ ] |
| `RAZORPAY_KEY_ID` | Live key id | [ ] |
| `RAZORPAY_KEY_SECRET` | Live key secret | [ ] |
| `RAZORPAY_WEBHOOK_SECRET` | Secret you set when creating the webhook in Razorpay (section 3) | [ ] |
| `SHIPMOZO_PUBLIC_KEY` | Shipmozo dashboard → API keys | [ ] |
| `SHIPMOZO_PRIVATE_KEY` | Shipmozo dashboard → API keys | [ ] |
| `SHIPMOZO_WAREHOUSE_ID` | Registered pickup warehouse id | [ ] |
| `SHIPPING_WEBHOOK_TOKEN` | Random string; the same value goes in Shipmozo's webhook `x-api-key` header (section 3). Without it the shipping webhook is rejected in production. | [ ] |
| `STORAGE_PROVIDER` | `railway` (Railway Storage Bucket) or `aws` (S3 + CloudFront) | [ ] |
| `S3_PUBLIC_BASE_URL` | railway: `https://<railway-backend-host>/api/v1/media`; aws: CloudFront HTTPS origin. Buckets stay private. | [ ] |
| `STORAGE_BUCKET`, `STORAGE_ENDPOINT`, `STORAGE_REGION`, `STORAGE_ACCESS_KEY_ID`, `STORAGE_SECRET_ACCESS_KEY` | railway only: reference `${{Bucket.BUCKET}}`, `${{Bucket.ENDPOINT}}`, `${{Bucket.REGION}}`, `${{Bucket.ACCESS_KEY_ID}}`, `${{Bucket.SECRET_ACCESS_KEY}}` | [ ] |
| `STORAGE_URL_STYLE` | railway only: `virtual` or `path`, as shown in the bucket's Credentials tab | [ ] |
| `S3_BUCKET`, `S3_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | aws only | [ ] |
| Railway bucket → Settings → Browser access (CORS) | railway only: add the admin production origin so the admin can PUT images | [ ] |
| `BUSINESS_GST_REGISTERED` | Explicitly `false` for a non-GST business; set `true` only after registration | [ ] |
| `BUSINESS_LEGAL_NAME` | Legal/proprietorship name (printed on invoices) | [ ] |
| `BUSINESS_ADDRESS` | Real business address (printed on invoices) | [ ] |
| `BUSINESS_STATE` | e.g. `Maharashtra` | [ ] |
| `BUSINESS_GSTIN` | Required only when `BUSINESS_GST_REGISTERED=true` | [ ] |
| `BUSINESS_STATE_CODE` | Required only when `BUSINESS_GST_REGISTERED=true` | [ ] |
| `SHIPPING_GST_PERCENT` | Required only when `BUSINESS_GST_REGISTERED=true` | [ ] |
| `SHIPPING_HSN_CODE` | Required only when `BUSINESS_GST_REGISTERED=true` | [ ] |
| `STORE_NAME` | `LucubraElec` (default `ElectroMart` is rejected) | [ ] |
| `STORE_URL` | `https://lucubraelec.in` (must be HTTPS, not the default) | [ ] |
| `CHECKOUT_ENABLED` | `false` for first deploy; flip to `true` in step 5 | [ ] |
| `PARTIAL_PAYMENT_ENABLED` | `true` | [ ] |
| `PARTIAL_PAYMENT_DEFAULT_PERCENT` | `20` (1–100; product `advance_percent` can raise it per item) | [ ] |
| `ALLOW_FULL_COD` | `false` | [ ] |
| `ADMIN_EMAIL` | First admin login (used only when the admins collection is empty) | [ ] |
| `ADMIN_PASSWORD` | Strong temporary password; change it after first login | [ ] |

### 1b. Required before enabling guest checkout

| Variable | Value | Done |
|---|---|---|
| `TURNSTILE_SECRET_KEY` | Cloudflare Turnstile widget secret | [ ] |
| `TURNSTILE_TEST_BYPASS` | `false` (exact string; no trailing comma) | [ ] |

The `guest_checkout_enabled` flag cannot be switched on in production until
both are set, and the backend refuses to start if the flag is on without them.

### 1c. Recommended

| Variable | Value | Done |
|---|---|---|
| `SENTRY_DSN` | Backend Sentry project DSN | [ ] |
| `REDIS_ADDR` | Upstash/Redis `host:port`. Without it, rate limits are per-instance and the catalog cache is disabled. | [ ] |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, `SMTP_PASS`, `SMTP_FROM`, `SMTP_FROM_NAME` | Order confirmation emails (Zoho or similar) | [ ] |
| `CONTACT_NOTIFY_EMAIL` | Where contact-form messages are forwarded | [ ] |
| `WAREHOUSE_PINCODE` | Your pickup pincode (used for delivery estimates) | [ ] |
| `LOG_FORMAT` | `json` | [ ] |

### 1d. Leave at defaults or unset

`OTP_SERVICE` (phone login stays off), `MSG91_*`, `STRIPE_*`, `CASHFREE_*`,
`WHATSAPP_*`, `DEFAULT_GST_PERCENT`, `DEFAULT_HSN_CODE`, `RETURN_WINDOW_DAYS`
(7), `PENDING_ORDER_TTL_MINUTES` (30), `OPS_*`, `SENTRY_MAX_EVENTS_PER_HOUR`.

---

## 2. Vercel — frontend variables

Set under Project → Settings → Environment Variables → **Production**. After
adding them, trigger a redeploy (Deployments → ⋯ → Redeploy); Vite bakes
`VITE_*` values in at build time.

### 2a. Storefront (`ecom-store`) — build fails without the first group

| Variable | Value | Done |
|---|---|---|
| `VITE_API_URL` | `https://<railway-backend-host>/api/v1` | [ ] |
| `VITE_GOOGLE_CLIENT_ID` | Same as backend `GOOGLE_CLIENT_ID` | [ ] |
| `VITE_BUSINESS_LEGAL_NAME` | Same as backend | [ ] |
| `VITE_BUSINESS_ADDRESS` | Same as backend | [ ] |
| `VITE_SUPPORT_EMAIL` | Customer support email | [ ] |
| `VITE_SUPPORT_PHONE` | Customer support phone | [ ] |
| `VITE_BUSINESS_GST_REGISTERED` | Match backend `BUSINESS_GST_REGISTERED` | [ ] |
| `VITE_BUSINESS_GSTIN` | Required only when registered | [ ] |
| `VITE_GRIEVANCE_OFFICER_NAME` | Required by Consumer Protection (E-Commerce) Rules 2020 | [ ] |
| `VITE_GRIEVANCE_OFFICER_EMAIL` | | [ ] |
| `VITE_GRIEVANCE_OFFICER_PHONE` | | [ ] |

Optional:

| Variable | Value | Done |
|---|---|---|
| `VITE_STORE_NAME` | `LucubraElec` | [ ] |
| `VITE_TURNSTILE_SITE_KEY` | Turnstile widget **site** key (public). Required before guest checkout; without it the storefront shows "Guest checkout is temporarily unavailable". | [ ] |
| `VITE_SENTRY_DSN` | Storefront Sentry project DSN | [ ] |
| `VITE_GA4_MEASUREMENT_ID` | `G-…` | [ ] |
| `VITE_META_PIXEL_ID` | | [ ] |
| `VITE_RETURN_WINDOW_DAYS` | `7` (display only; backend enforces) | [ ] |
| `VITE_INSTAGRAM_URL`, `VITE_INSTAGRAM_HANDLE`, `VITE_YOUTUBE_URL`, `VITE_YOUTUBE_HANDLE`, `VITE_FACEBOOK_URL`, `VITE_FACEBOOK_HANDLE` | Blank hides the link | [ ] |

### 2b. Admin panel (`admin-panel`)

| Variable | Value | Done |
|---|---|---|
| `VITE_API_URL` | `https://<railway-backend-host>/api/v1` | [ ] |
| `VITE_STORE_NAME` | `LucubraElec` | [ ] |
| `VITE_STORE_URL` | `https://lucubraelec.in` | [ ] |
| `VITE_SENTRY_DSN` | Admin Sentry project DSN (optional) | [ ] |

Admin credentials are **not** Vite variables; they live in Railway (`ADMIN_EMAIL`/`ADMIN_PASSWORD`).

---

## 3. Provider dashboards — origins and webhooks

| Where | What | Done |
|---|---|---|
| Razorpay → Settings → Webhooks | URL `https://<railway-backend-host>/api/v1/payment/webhook`, secret = `RAZORPAY_WEBHOOK_SECRET`, event: `payment.captured` (the only event the backend acts on) | [ ] |
| Razorpay → Settings → Payment Capture | Auto-capture **on**. The code does not send a capture flag; manual capture would leave orders unpaid. | [ ] |
| Shipmozo → Webhooks | URL `https://<railway-backend-host>/api/v1/shipping/webhook`, header `x-api-key: <SHIPPING_WEBHOOK_TOKEN>` | [ ] |
| Shipmozo → Warehouse | Pickup warehouse registered; its id is `SHIPMOZO_WAREHOUSE_ID` | [ ] |
| Google Cloud → OAuth client | Authorized JavaScript origins: `https://lucubraelec.in` and `https://www.lucubraelec.in` | [ ] |
| Cloudflare Turnstile → widget | Hostnames: `lucubraelec.in`, `www.lucubraelec.in` | [ ] |
| MongoDB Atlas → Network Access | Allow only Railway's documented egress IP/CIDR (or use private networking/peering). Never allow `0.0.0.0/0`; the database must not be internet-exposed even with a strong password. | [ ] |
| Vercel → both projects → Domains | `lucubraelec.in` + `www` on storefront, `admin.lucubraelec.in` on admin; DNS records applied | [ ] |
| Railway → backend → Settings → Domains | Custom API domain (optional) or note the generated host used in `VITE_API_URL` | [ ] |

---

## 4. First deploy verification (checkout still disabled)

| Check | How | Done |
|---|---|---|
| Backend booted | Railway logs show `E-Commerce Core Service … starting`; no `unsafe production configuration` line | [ ] |
| Readiness | `curl https://<backend>/ready` returns `{"status":"ready"}` | [ ] |
| Admin → Operations | Every row under "Dependency configuration" with Required = yes shows Ready | [ ] |
| Admin login | Log in with `ADMIN_EMAIL`, then change the password | [ ] |
| Storefront loads | Home renders catalog; browser console has **no CORS errors** | [ ] |
| Google sign-in | Sign in on the storefront with a real Google account | [ ] |
| Catalog | Create one real product in admin with price, stock, weight and dimensions. GST % and HSN are required only in registered mode. It appears on the storefront with its image (served from `S3_PUBLIC_BASE_URL`) | [ ] |
| Checkout gate | Storefront checkout shows "temporarily unavailable" (expected while `CHECKOUT_ENABLED=false`) | [ ] |

---

## 5. Live rehearsal (one evening, real money, ₹1–₹50)

Set `CHECKOUT_ENABLED=true` in Railway and redeploy, then:

| Step | Expected | Done |
|---|---|---|
| Place a **full-payment** order with a real card/UPI | Razorpay modal opens, payment succeeds, order shows `confirmed` in admin within seconds | [ ] |
| Razorpay dashboard | Payment shows **captured** (not authorized) | [ ] |
| Admin → order → View Invoice | Invoice opens in a new tab with `INV-…`; GSTIN and tax split appear only in registered mode | [ ] |
| Customer → My Orders → Cancel | Order shows `cancelled`; payment shows `refund_pending` then `refunded`; refund visible in Razorpay dashboard | [ ] |
| Credit note | Admin → order → Credit Note button appears and opens | [ ] |
| Place a **partial-payment** order (default 20% advance) | Advance charged; `COD due` shown in admin | [ ] |
| Admin → Push to Shipmozo | Order moves to `processing`, "Awaiting manual courier assignment" with Shipmozo reference | [ ] |
| Shipmozo dashboard → New orders → assign courier | Within 10 minutes admin shows "Courier assigned (AWB)" and the customer sees tracking | [ ] |
| Cancel the shipment in Shipmozo, then cancel the order in admin | Local cancel is blocked until Shipmozo confirms, then succeeds and refunds the advance | [ ] |
| Admin → Operations → Active anomalies | Empty, or only items you understand | [ ] |
| Sentry | Both projects received at least one event (trigger a bad URL) | [ ] |

If any row fails, fix the configuration (not the code) first; every path above
is covered by automated tests against a mock provider.

---

## 6. Switch on the remaining features

| Action | Where | Done |
|---|---|---|
| Enable `guest_checkout_enabled` (only after 1b and the Turnstile hostname are done) | Admin → Feature Flags | [ ] |
| Leave `phone_login_enabled` **off** (Google-only launch) | Admin → Feature Flags | [ ] |
| Leave `website_maintenance` **off** | Admin → Feature Flags | [ ] |
| Add UptimeRobot monitors for `https://<backend>/ready`, the storefront and the admin | uptimerobot.com | [ ] |
| Keep `OPS_RUNBOOK.md` open on launch day; every anomaly code in Admin → Operations is explained there | | [ ] |

---

## Rollback

- Frontend: Vercel → Deployments → previous build → Promote to Production.
- Backend: Railway → Deployments → previous deployment → Redeploy.
- Emergency stop for new orders without a deploy: Admin → Feature Flags →
  `website_maintenance` **on** (tracking and existing orders keep working), or
  set `CHECKOUT_ENABLED=false` in Railway and redeploy.
