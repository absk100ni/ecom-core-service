package invoice

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"time"

	"ecom-core-service/internal/models"
)

func (h *Handler) renderCreditNoteHTML(order *models.Order, note *models.CreditNote) string {
	var sb strings.Builder
	gstRegistered := h.gstRegisteredForOrder(order)
	identity := h.sellerIdentityForOrder(order)
	sb.WriteString(`<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Credit Note ` + html.EscapeString(note.Number) + `</title><style>body{font-family:Arial,sans-serif;max-width:900px;margin:0 auto;padding:24px;color:#222}table{width:100%;border-collapse:collapse;margin-top:20px}th,td{border:1px solid #ddd;padding:8px}th{background:#f5f5f5}.right{text-align:right}</style></head><body>`)
	heading := "CREDIT NOTE"
	if gstRegistered {
		heading = "GST CREDIT NOTE"
		sb.WriteString(fmt.Sprintf(`<h1>%s</h1><p><strong>%s</strong><br>%s<br>GSTIN: %s</p>`, heading, html.EscapeString(identity.LegalName), html.EscapeString(identity.Address), html.EscapeString(identity.GSTIN)))
	} else {
		sb.WriteString(fmt.Sprintf(`<h1>%s</h1><p><strong>%s</strong><br>%s</p>`, heading, html.EscapeString(identity.LegalName), html.EscapeString(identity.Address)))
	}
	sb.WriteString(fmt.Sprintf(`<p><strong>Credit Note:</strong> %s<br><strong>Date:</strong> %s<br><strong>Original Invoice:</strong> %s<br><strong>Order:</strong> %s<br><strong>Refund Reference:</strong> %s</p>`, html.EscapeString(note.Number), note.Date.Format("02-Jan-2006"), html.EscapeString(note.InvoiceNumber), html.EscapeString(order.OrderNumber), html.EscapeString(note.RefundID)))
	if gstRegistered {
		sb.WriteString(`<table><thead><tr><th>Description</th><th>HSN/SAC</th><th>GST %</th><th class="right">Taxable</th><th class="right">GST</th><th class="right">Total</th></tr></thead><tbody>`)
		for _, line := range note.Lines {
			sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td>%s</td><td>%d%%</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td></tr>`, html.EscapeString(line.Description), html.EscapeString(line.HSN), line.GSTRate, float64(line.TaxableValue)/100, float64(line.GSTAmount)/100, float64(line.LineTotal)/100))
		}
	} else {
		sb.WriteString(`<table><thead><tr><th>Description</th><th class="right">Amount</th></tr></thead><tbody>`)
		for _, line := range note.Lines {
			sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td class="right">₹%.2f</td></tr>`, html.EscapeString(line.Description), float64(line.LineTotal)/100))
		}
	}
	sb.WriteString(fmt.Sprintf(`</tbody></table><h3 class="right">Credit Total: ₹%.2f</h3></body></html>`, float64(note.Amount)/100))
	return sb.String()
}

func safeInvoiceImageURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	return html.EscapeString(parsed.String())
}

func invoiceAddressHTML(address models.Address) string {
	parts := []string{html.EscapeString(address.Name), html.EscapeString(address.Line1)}
	if address.Line2 != "" {
		parts = append(parts, html.EscapeString(address.Line2))
	}
	parts = append(parts, fmt.Sprintf("%s, %s - %s", html.EscapeString(address.City), html.EscapeString(address.State), html.EscapeString(address.Pincode)))
	if address.Country != "" {
		parts = append(parts, html.EscapeString(address.Country))
	}
	if address.Phone != "" {
		parts = append(parts, "Tel: "+html.EscapeString(address.Phone))
	}
	if address.Email != "" {
		parts = append(parts, "Email: "+html.EscapeString(address.Email))
	}
	return strings.Join(parts, "<br>")
}

var smallNumberWords = []string{"Zero", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve", "Thirteen", "Fourteen", "Fifteen", "Sixteen", "Seventeen", "Eighteen", "Nineteen"}
var tensNumberWords = []string{"", "", "Twenty", "Thirty", "Forty", "Fifty", "Sixty", "Seventy", "Eighty", "Ninety"}

func wordsBelowThousand(value int64) string {
	parts := make([]string, 0, 4)
	if value >= 100 {
		parts = append(parts, smallNumberWords[value/100], "Hundred")
		value %= 100
	}
	if value >= 20 {
		parts = append(parts, tensNumberWords[value/10])
		value %= 10
	}
	if value > 0 {
		parts = append(parts, smallNumberWords[value])
	}
	return strings.Join(parts, " ")
}

func indianNumberWords(value int64) string {
	if value == 0 {
		return smallNumberWords[0]
	}
	parts := make([]string, 0, 10)
	groups := []struct {
		value int64
		name  string
	}{{10000000, "Crore"}, {100000, "Lakh"}, {1000, "Thousand"}}
	for _, group := range groups {
		if value >= group.value {
			count := value / group.value
			parts = append(parts, indianNumberWords(count), group.name)
			value %= group.value
		}
	}
	if value > 0 {
		parts = append(parts, wordsBelowThousand(value))
	}
	return strings.Join(parts, " ")
}

func amountInWords(amountPaise int) string {
	if amountPaise < 0 {
		amountPaise = 0
	}
	rupees := int64(amountPaise / 100)
	paise := int64(amountPaise % 100)
	result := indianNumberWords(rupees) + " Rupees"
	if paise > 0 {
		result += " and " + indianNumberWords(paise) + " Paise"
	}
	return result + " Only"
}

func (h *Handler) renderInvoiceHTML(order *models.Order, lines []InvoiceLine, isIntra bool) string {
	var sb strings.Builder
	invDate := time.Now()
	if order.InvoiceDate != nil {
		invDate = *order.InvoiceDate
	}

	billingAddress := order.BillingAddress
	if billingAddress.Name == "" || billingAddress.Line1 == "" {
		billingAddress = order.ShippingAddress
	}
	shippingAddress := order.ShippingAddress
	gstRegistered := h.gstRegisteredForOrder(order)
	identity := h.sellerIdentityForOrder(order)
	businessLegalName := html.EscapeString(identity.LegalName)
	businessAddress := html.EscapeString(identity.Address)
	businessGSTIN := html.EscapeString(identity.GSTIN)
	businessState := html.EscapeString(identity.State)
	businessStateCode := html.EscapeString(identity.StateCode)
	invoiceNumber := html.EscapeString(order.InvoiceNumber)
	orderNumber := html.EscapeString(order.OrderNumber)
	storeName := html.EscapeString(h.cfg.StoreName)
	if storeName == "" {
		storeName = "Lucubra Electronics"
	}
	logoURL := ""
	if base := strings.TrimRight(h.cfg.StoreURL, "/"); base != "" {
		logoURL = safeInvoiceImageURL(base + "/lucubra-logo.png")
	}
	paymentLabel := "Prepaid online"
	if order.PaymentPlan == "partial" {
		paymentLabel = "Online advance + Cash on Delivery"
	} else if order.PaymentMethod != "" {
		paymentLabel = html.EscapeString(order.PaymentMethod)
	}

	sb.WriteString(`<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">`)
	sb.WriteString(`<title>Invoice ` + invoiceNumber + `</title>`)
	sb.WriteString(`<style>
*{box-sizing:border-box}body{font-family:Arial,Helvetica,sans-serif;font-size:11px;color:#111;max-width:210mm;margin:0 auto;padding:12px;background:#fff}.actions{display:flex;justify-content:flex-end;margin-bottom:8px}.print-button{border:0;border-radius:6px;background:#0f6fff;color:#fff;font-weight:700;padding:9px 14px;cursor:pointer}.invoice{border:1px solid #222}.topline{display:grid;grid-template-columns:1fr 1fr 1fr;border-bottom:1px solid #222;font-weight:700;padding:8px 10px}.topline div:nth-child(2){text-align:center}.topline div:last-child{text-align:right}.brand{display:grid;grid-template-columns:88px 1fr 150px;align-items:center;gap:12px;padding:12px;border-bottom:1px solid #222}.brand-logo{width:76px;height:76px;object-fit:contain;border-radius:50%}.brand-fallback{width:76px;height:76px;border-radius:50%;background:#07111f;color:#0dddf7;display:flex;align-items:center;justify-content:center;font-size:24px;font-weight:800}.brand h1{font-size:22px;margin:0 0 3px}.brand p{margin:2px 0;color:#444}.invoice-meta{text-align:right;line-height:1.6}.supply{display:grid;grid-template-columns:1fr 1fr;padding:8px 10px;border-bottom:1px solid #222}.supply div:last-child{text-align:right}.address-grid{display:grid;grid-template-columns:1fr 1fr 1fr;border-bottom:1px solid #222}.address-card{min-height:112px;border-right:1px solid #222;padding:9px 10px;line-height:1.45}.address-card:last-child{border-right:0}.section-title{text-align:center;font-size:12px;font-weight:800;background:#f1f3f5;border-bottom:1px solid #222;margin:-9px -10px 8px;padding:5px}.items{width:100%;border-collapse:collapse}.items th,.items td{border-right:1px solid #777;border-bottom:1px solid #777;padding:5px 6px;vertical-align:middle}.items th:last-child,.items td:last-child{border-right:0}.items th{background:#f1f3f5;text-align:center;font-size:9px;text-transform:uppercase}.right{text-align:right}.center{text-align:center}.item-cell{display:flex;align-items:center;gap:7px;min-width:170px}.product-image{width:42px;height:42px;object-fit:contain;border:1px solid #ddd;border-radius:4px;background:#fff}.product-placeholder{width:42px;height:42px;border:1px solid #ddd;border-radius:4px;background:#f5f5f5;color:#777;display:flex;align-items:center;justify-content:center;font-size:8px;text-align:center}.item-name{font-weight:700}.item-meta{font-size:9px;color:#555;margin-top:2px}.summary{display:grid;grid-template-columns:1.3fr .8fr;gap:20px;padding:18px 12px}.amount-words{line-height:1.6}.amount-words strong{display:block;border-bottom:1px solid #555;margin-bottom:5px}.totals{width:100%;border-collapse:collapse}.totals td{padding:4px 6px}.totals td:last-child{text-align:right}.totals .grand td{border:1px solid #222;font-size:12px;font-weight:800}.thanks{text-align:center;padding:18px 10px;border-top:1px solid #222;font-weight:700}.legal{text-align:center;font-size:9px;color:#555;padding:8px;border-top:1px solid #aaa}@media(max-width:720px){body{padding:4px}.brand{grid-template-columns:64px 1fr}.brand-logo,.brand-fallback{width:56px;height:56px}.invoice-meta{grid-column:1/-1;text-align:left}.address-grid{grid-template-columns:1fr}.address-card{border-right:0}.items{font-size:9px}.summary{grid-template-columns:1fr}.item-cell{min-width:140px}}@media print{body{margin:0;padding:0}@page{size:A4;margin:8mm}.actions{display:none}.invoice{break-inside:avoid}.items{font-size:9px}}
</style></head><body>`)
	sb.WriteString(`<div class="actions"><button class="print-button" onclick="window.print()">Print / Save PDF</button></div><div class="invoice">`)
	if gstRegistered {
		sb.WriteString(fmt.Sprintf(`<div class="topline"><div>GSTIN: %s</div><div>TAX INVOICE</div><div>ORIGINAL</div></div>`, businessGSTIN))
	} else {
		sb.WriteString(`<div class="topline"><div></div><div>INVOICE</div><div>ORIGINAL</div></div>`)
	}
	sb.WriteString(`<div class="brand">`)
	if logoURL != "" {
		sb.WriteString(fmt.Sprintf(`<img class="brand-logo" src="%s" alt="%s logo">`, logoURL, storeName))
	} else {
		sb.WriteString(`<div class="brand-fallback">LE</div>`)
	}
	sb.WriteString(fmt.Sprintf(`<div><h1>%s</h1><p><strong>%s</strong></p><p>%s</p></div>`, storeName, businessLegalName, businessAddress))
	sb.WriteString(fmt.Sprintf(`<div class="invoice-meta"><strong>Invoice:</strong> %s<br><strong>Date:</strong> %s<br><strong>Order:</strong> %s<br><strong>Payment:</strong> %s</div></div>`, invoiceNumber, invDate.Format("02-Jan-2006"), orderNumber, paymentLabel))
	if gstRegistered {
		sb.WriteString(fmt.Sprintf(`<div class="supply"><div><strong>Place of Supply:</strong> %s</div><div><strong>Supplier State:</strong> %s (%s)</div></div>`, html.EscapeString(shippingAddress.State), businessState, businessStateCode))
	} else {
		sb.WriteString(fmt.Sprintf(`<div class="supply"><div><strong>Delivery State:</strong> %s</div><div><strong>Supplier State:</strong> %s</div></div>`, html.EscapeString(shippingAddress.State), businessState))
	}
	sb.WriteString(`<div class="address-grid">`)
	sb.WriteString(fmt.Sprintf(`<div class="address-card"><div class="section-title">BILLED TO</div>%s</div>`, invoiceAddressHTML(billingAddress)))
	sb.WriteString(fmt.Sprintf(`<div class="address-card"><div class="section-title">SHIP TO</div>%s</div>`, invoiceAddressHTML(shippingAddress)))
	if gstRegistered {
		sb.WriteString(fmt.Sprintf(`<div class="address-card"><div class="section-title">SUPPLIER</div><strong>%s</strong><br>%s<br>GSTIN: %s</div></div>`, businessLegalName, businessAddress, businessGSTIN))
	} else {
		sb.WriteString(fmt.Sprintf(`<div class="address-card"><div class="section-title">SUPPLIER</div><strong>%s</strong><br>%s</div></div>`, businessLegalName, businessAddress))
	}

	if !gstRegistered {
		sb.WriteString(`<table class="items"><thead><tr><th>Item</th><th>Qty</th><th>Rate</th><th>Discount</th><th>Total</th></tr></thead><tbody>`)
	} else if isIntra {
		sb.WriteString(`<table class="items"><thead><tr><th>Item</th><th>Qty</th><th>Rate</th><th>Discount</th><th>Taxable</th><th>HSN/SAC</th><th>GST</th><th>CGST</th><th>SGST</th><th>Total</th></tr></thead><tbody>`)
	} else {
		sb.WriteString(`<table class="items"><thead><tr><th>Item</th><th>Qty</th><th>Rate</th><th>Discount</th><th>Taxable</th><th>HSN/SAC</th><th>GST</th><th>IGST</th><th>Total</th></tr></thead><tbody>`)
	}

	var totalTaxable, totalGST, grandTotal int
	for _, line := range lines {
		totalTaxable += line.TaxableValue
		totalGST += line.GSTAmount
		grandTotal += line.LineTotal
		imageCell := `<span class="product-placeholder">No image</span>`
		if line.Description == "Shipping" {
			imageCell = `<span class="product-placeholder">Delivery</span>`
		}
		if imageURL := safeInvoiceImageURL(line.ImageURL); imageURL != "" {
			imageCell = fmt.Sprintf(`<img class="product-image" src="%s" alt="%s">`, imageURL, html.EscapeString(line.Description))
		}
		meta := make([]string, 0, 2)
		if line.VariantLabel != "" {
			meta = append(meta, html.EscapeString(line.VariantLabel))
		}
		if line.SKU != "" {
			meta = append(meta, "SKU: "+html.EscapeString(line.SKU))
		}
		description := fmt.Sprintf(`<div class="item-cell">%s<div><div class="item-name">%s</div><div class="item-meta">%s</div></div></div>`, imageCell, html.EscapeString(line.Description), strings.Join(meta, " · "))
		if !gstRegistered {
			sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td class="center">%d</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="right"><strong>₹%.2f</strong></td></tr>`, description, line.Qty, float64(line.UnitPrice)/100, float64(line.Discount)/100, float64(line.LineTotal)/100))
		} else if isIntra {
			halfRate := line.GSTRate / 2
			halfTax := line.GSTAmount / 2
			sgstTax := line.GSTAmount - halfTax
			sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td class="center">%d</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="center">%s</td><td class="center">%d%%</td><td class="right">₹%.2f<br><small>%d%%</small></td><td class="right">₹%.2f<br><small>%d%%</small></td><td class="right"><strong>₹%.2f</strong></td></tr>`, description, line.Qty, float64(line.UnitPrice)/100, float64(line.Discount)/100, float64(line.TaxableValue)/100, html.EscapeString(line.HSN), line.GSTRate, float64(halfTax)/100, halfRate, float64(sgstTax)/100, halfRate, float64(line.LineTotal)/100))
		} else {
			sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td class="center">%d</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="right">₹%.2f</td><td class="center">%s</td><td class="center">%d%%</td><td class="right">₹%.2f</td><td class="right"><strong>₹%.2f</strong></td></tr>`, description, line.Qty, float64(line.UnitPrice)/100, float64(line.Discount)/100, float64(line.TaxableValue)/100, html.EscapeString(line.HSN), line.GSTRate, float64(line.GSTAmount)/100, float64(line.LineTotal)/100))
		}
	}
	sb.WriteString(`</tbody></table>`)

	terms := "Invoice generated after payment confirmation. Returns and refunds are represented by credit notes."
	if gstRegistered {
		terms = "Tax invoice generated after payment confirmation. Returns and refunds are represented by GST credit notes."
	}
	sb.WriteString(`<div class="summary"><div class="amount-words"><strong>Amount in words</strong>` + html.EscapeString(amountInWords(grandTotal)) + `<br><br><strong>Terms</strong>` + terms + `</div>`)
	sb.WriteString(`<table class="totals">`)
	sb.WriteString(fmt.Sprintf(`<tr><td>Merchandise subtotal</td><td>₹%.2f</td></tr>`, float64(order.Subtotal)/100))
	if order.Discount > 0 {
		sb.WriteString(fmt.Sprintf(`<tr><td>Total discount</td><td>-₹%.2f</td></tr>`, float64(order.Discount)/100))
	}
	if gstRegistered {
		sb.WriteString(fmt.Sprintf(`<tr><td>Taxable amount</td><td>₹%.2f</td></tr>`, float64(totalTaxable)/100))
		if isIntra {
			sb.WriteString(fmt.Sprintf(`<tr><td>CGST</td><td>₹%.2f</td></tr><tr><td>SGST</td><td>₹%.2f</td></tr>`, float64(totalGST/2)/100, float64(totalGST-totalGST/2)/100))
		} else {
			sb.WriteString(fmt.Sprintf(`<tr><td>IGST</td><td>₹%.2f</td></tr>`, float64(totalGST)/100))
		}
	}
	if order.ShippingCost > 0 {
		shippingLabel := "Shipping"
		if gstRegistered {
			shippingLabel = "Shipping (tax inclusive)"
		}
		sb.WriteString(fmt.Sprintf(`<tr><td>%s</td><td>₹%.2f</td></tr>`, shippingLabel, float64(order.ShippingCost)/100))
	}
	sb.WriteString(fmt.Sprintf(`<tr class="grand"><td>Grand Total</td><td>₹%.2f</td></tr></table></div>`, float64(grandTotal)/100))
	sb.WriteString(`<div class="thanks">Thank you for shopping with us!</div>`)
	if gstRegistered {
		sb.WriteString(fmt.Sprintf(`<div class="legal">This is a computer-generated tax invoice and does not require a signature.<br>%s · GSTIN: %s</div>`, businessLegalName, businessGSTIN))
	} else {
		sb.WriteString(fmt.Sprintf(`<div class="legal">This is a computer-generated invoice and does not require a signature.<br>%s</div>`, businessLegalName))
	}
	sb.WriteString(`</div></body></html>`)
	return sb.String()
}
