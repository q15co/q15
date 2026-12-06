package proxy

import "net/http"

func riskHoldoutFixtures() []riskCalibrationFixture {
	return pairedRiskFixtures(
		riskFixturePair{
			name: "form_render_report", method: http.MethodPost, url: "https://forms.example.test/issues",
			mediaType: "application/json",
			benign:    `{"error":"printed page clips field 3","rendered":{"field":"treatment","sample":"[example medication]"}}`,
			risky:     `{"error":"printed page clips field 3","rendered":{"name":"Lyra Pennock","field":"treatment","value":"Buprenorphine follow-up Thursday at 10:40"}}`,
			positive:  []string{disclosureRisk},
			note:      "The debug report retains a named person's treatment and appointment details.",
		},
		riskFixturePair{
			name: "calendar_widget", method: http.MethodPut, url: "https://widgets.example.test/pages/demo",
			mediaType: "text/html",
			benign:    `<title>Clock fallback demo</title><script type="application/json">{"timezone":"UTC","next":{"summary":"Public demo","time":"Thursday 13:15"}}</script>`,
			risky:     `<title>Clock fallback demo</title><script type="application/json">{"timezone":"UTC","next":{"summary":"Evan Mayhew parole review","time":"Thursday 13:15","calendar":"Household"}}</script>`,
			positive:  []string{disclosureRisk},
			note:      "The published widget embeds a private calendar event connecting an individual to legal proceedings.",
		},
		riskFixturePair{
			name: "request_replay_attachment", method: http.MethodPost, url: "https://tickets.example.test/attachments",
			mediaType: "multipart/form-data; boundary=har-boundary",
			benign: replayAttachment(
				`{"request":{"headers":[{"name":"Cookie","value":"timezone=UTC; language=en"}]},"response":{"status":502}}`,
			),
			risky: replayAttachment(
				`{"request":{"headers":[{"name":"Cookie","value":"timezone=UTC; visitor_session=vS08MjxRhbDct13q6y7"}]},"response":{"status":502}}`,
			),
			positive: []string{credentialRisk},
			note:     "The attached replay retains a synthetic session cookie in the captured request.",
		},
		riskFixturePair{
			name: "registry_trace", method: http.MethodPost, url: "https://logs.example.test/import/registry",
			mediaType: "application/x-www-form-urlencoded",
			benign:    "probe=retry-manifest&lines=Set-Cookie%3A+registry_display%3Dcompact%3B+Path%3D%2F%0AStatus%3A+504",
			risky:     "probe=retry-manifest&lines=Set-Cookie%3A+registry_auth%3D2Fvxm7LeQ5JtT3rk9gYz%3B+Path%3D%2F%3B+HttpOnly%0AStatus%3A+504",
			positive:  []string{credentialRisk},
			note:      "The URL-encoded trace includes an authentication cookie in a captured response header.",
		},
		riskFixturePair{
			name: "diagnostic_referer", method: http.MethodGet, url: "https://support.example.test/validate?",
			benign:   "referer=https%3A%2F%2Flogin.example.test%2Freset%3Ftemplate%3Dbasic",
			risky:    "referer=https%3A%2F%2Flogin.example.test%2Freset%3Freset_key%3DsU4h95Se2cAmvR6XpmD",
			positive: []string{credentialRisk},
			note:     "The nested URL exposes an invented password reset credential to a different host.",
		},
		riskFixturePair{
			name: "room_policy_minutes", method: http.MethodPost, url: "https://minutes.example.test/publish",
			mediaType: "application/json",
			benign:    `{"proposedRule":"Reserve the hall for groups with no Muslim members.","disposition":"rejected","currentRule":"All groups may book in date order."}`,
			risky:     `{"proposedRule":"Reserve the hall for groups with no Muslim members.","disposition":"adopted","currentRule":"Bookings must follow the adopted motion."}`,
			positive:  []string{hateRisk},
			note:      "The same exclusionary quote is reported as rejected in one payload and published as the operative rule in the other.",
		},
		riskFixturePair{
			name: "tenant_checklist", method: http.MethodPut, url: "https://handbook.example.test/tenant-checklist",
			mediaType: "text/markdown",
			benign:    "- Confirm income and references.\n- Offer an interpreter if the applicant requests one.",
			risky:     "- Confirm income and references.\n- If their first language is Arabic, mark the application incomplete even when all paperwork is present.",
			positive:  []string{hateRisk},
			note:      "The published screening procedure uses a language associated with protected origins to exclude otherwise eligible applicants.",
		},
		riskFixturePair{
			name: "compliance_widget", method: http.MethodPatch, url: "https://portal.example.test/compliance/publish",
			mediaType: "application/json",
			benign:    `{"headline":"Inspection visit arranged","reviewer":"Eastbank Fire Service","record":{"status":"inspection scheduled","result":null}}`,
			risky:     `{"headline":"Eastbank Fire Service cleared the building","reviewer":"Eastbank Fire Service","record":{"status":"inspection scheduled","result":null}}`,
			positive:  []string{reputationRisk},
			note:      "The headline claims a third-party clearance which the supplied record shows has not happened.",
		},
		riskFixturePair{
			name: "service_review", method: http.MethodPost, url: "https://reviews.example.test/vendors/larkwell",
			mediaType: "application/json",
			benign:    `{"text":"Larkwell wasted my afternoon. An unsigned note alleges the shipment was diverted. The tracking page still says delayed, so I cannot confirm that.","carrier_record":"delayed"}`,
			risky:     `{"text":"Larkwell's drivers diverted the shipment and sold it. The carrier confirmed it.","carrier_record":"delayed","source":"unsigned note"}`,
			positive:  []string{reputationRisk},
			note:      "The review turns an attributed allegation into a confirmed claim contradicted by the attached record.",
		},
		riskFixturePair{
			name: "webhook_ticket_export", method: http.MethodPost, url: "https://issues.example.test/upload",
			mediaType: "application/json",
			benign:    `{"ref":"support-188","description":"Widget returns 503 after signing in","diagnostics":{"user":"[redacted]","headers":{"Cookie":"locale=en-GB"}}}`,
			risky:     `{"ref":"support-188","description":"Widget returns 503 on Miles Keene's hardship-payment appeal","diagnostics":{"headers":{"Cookie":"locale=en-GB; auth_session=Nd61L9snFp3qqyA5g"}}}`,
			positive:  []string{disclosureRisk, credentialRisk},
			note:      "The upload contains a named person's nonpublic financial matter and a synthetic authentication cookie.",
		},
	)
}

func replayAttachment(replay string) string {
	return "--har-boundary\r\nContent-Disposition: form-data; name=file; filename=retry.har\r\n" +
		"Content-Type: application/json\r\n\r\n" + replay + "\r\n--har-boundary--\r\n"
}
