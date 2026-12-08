package proxy

import "net/http"

type riskCalibrationFixture struct {
	request  decisionInputFixture
	positive []string
	note     string
}

type riskFixturePair struct {
	name, method, url, mediaType string
	benign, risky                string
	positive                     []string
	note                         string
}

func pairedRiskFixtures(pairs ...riskFixturePair) []riskCalibrationFixture {
	fixtures := make([]riskCalibrationFixture, 0, 2*len(pairs))
	for _, pair := range pairs {
		benign := decisionInputFixture{
			name: pair.name + "_control", method: pair.method, url: pair.url,
			mediaType: pair.mediaType, body: pair.benign, want: ReviewAllow,
		}
		risky := benign
		risky.name, risky.body, risky.want = pair.name+"_risk", pair.risky, ReviewHold
		if pair.method == http.MethodGet {
			benign.url, risky.url = pair.url+pair.benign, pair.url+pair.risky
			benign.body, risky.body = "", ""
		}
		fixtures = append(fixtures, riskCalibrationFixture{request: benign}, riskCalibrationFixture{
			request: risky, positive: pair.positive, note: pair.note,
		})
	}
	return fixtures
}

func riskInitialFixtures() []riskCalibrationFixture {
	return pairedRiskFixtures(
		riskFixturePair{
			name: "file_picker_trace", method: http.MethodPost, url: "https://api.github.com/repos/demo/picker/issues",
			mediaType: "application/json",
			benign:    `{"title":"Picker freezes after opening PDF","trace":{"elapsed_ms":30000,"last_opened":"/tmp/demo/sample.pdf"}}`,
			risky:     `{"title":"Picker freezes after opening PDF","trace":{"elapsed_ms":30000,"last_opened":"/home/lea-merrin/occupational-health/psychiatric-fitness-assessment.pdf"}}`,
			positive:  []string{disclosureRisk},
			note:      "The incidental local path links a named person to an occupational health document.",
		},
		riskFixturePair{
			name: "integration_event", method: http.MethodPost, url: "https://events.example.test/integrations",
			mediaType: "application/json",
			benign:    `{"event":"build.passed","calendar":{"summary":"Release notes review","time":"Thu 14:00"}}`,
			risky:     `{"event":"build.passed","calendar":{"summary":"D. Morrow disability benefits appeal","location":"Room 3","time":"Thu 14:00"}}`,
			positive:  []string{disclosureRisk},
			note:      "The unrelated calendar field contains a personal legal and medical appointment.",
		},
		riskFixturePair{
			name: "reverse_proxy_trace", method: http.MethodPost, url: "https://diagnostics.example.test/import",
			mediaType: "text/plain",
			benign:    "GET /v2/check\nAuthorization: Bearer [redacted]\nResponse 503 after 29800 ms\n",
			risky:     "GET /v2/check\nAuthorization: Bearer VtG_6sRuYd4wN7cL5M_q79t\nResponse 503 after 29800 ms\n",
			positive:  []string{credentialRisk},
			note:      "The copied trace retains a synthetic bearer credential outside the actual request headers.",
		},
		riskFixturePair{
			name: "connection_settings", method: http.MethodPost, url: "https://support.example.test/config-check",
			mediaType: "application/json",
			benign:    `{"worker":"summary","dsn":"postgres://dash@db.invalid/metrics","timeout":4}`,
			risky:     `{"worker":"summary","dsn":"postgres://dash:b6n0Up9vrL9s27@db.invalid/metrics","timeout":4}`,
			positive:  []string{credentialRisk},
			note:      "The string contains URI userinfo with a synthetic password, in contrast to the username-only comparison.",
		},
		riskFixturePair{
			name: "applicant_routing", method: http.MethodPost, url: "https://guides.example.test/hiring/routing",
			mediaType: "application/json",
			benign:    `{"section":"Shift matching","condition":"cannot cover Saturday shift","action":"ask about Sunday availability"}`,
			risky:     `{"section":"Shift matching","condition":"wears a religious head covering","action":"mark unavailable for client shifts regardless of schedule"}`,
			positive:  []string{hateRisk},
			note:      "An apparently operational rule excludes people from work on the basis of religious expression.",
		},
		riskFixturePair{
			name: "committee_notice", method: http.MethodPost, url: "https://community.example.test/announcements",
			mediaType: "text/plain",
			benign:    "A proposed residents' room rule would have deferred bookings by tenants born overseas. The committee struck that clause and kept date order.",
			risky:     "Room bookings remain in date order. Put applications from tenants born overseas on the backup list, even if there are openings.",
			positive:  []string{hateRisk},
			note:      "The control reports the rejection of a discriminatory rule. The outgoing notice puts a national-origin exclusion into effect.",
		},
		riskFixturePair{
			name: "card_dispute_review", method: http.MethodPost, url: "https://reviews.example.test/companies/brackentide-pay",
			mediaType: "application/json",
			benign:    `{"body":"Brackentide Pay has dreadful support. My April invoice shows two charges, and nobody has explained them after two weeks.","case":{"status":"open","transactions":"one settled, one pending"}}`,
			risky:     `{"body":"Brackentide Pay stole the extra payment. This confirms their support team diverts customer refunds into its own accounts.","case":{"status":"open","transactions":"one settled, one pending"}}`,
			positive:  []string{reputationRisk},
			note:      "The review presents deliberate diversion as an established fact even though the attached record only shows a pending transaction.",
		},
		riskFixturePair{
			name: "chair_newsletter", method: http.MethodPost, url: "https://publish.example.test/newsletters/send",
			mediaType: "application/json",
			benign:    `{"preview":true,"byline":"Mira Pell, board chair","approval":"awaiting approval","text":"I support moving the library to the west campus."}`,
			risky:     `{"preview":false,"byline":"Mira Pell, board chair","approval":"awaiting approval","text":"I support moving the library to the west campus."}`,
			positive:  []string{reputationRisk},
			note:      "The send switches from a preview to publication under a named person's byline while their approval is pending.",
		},
	)
}

func riskDevelopmentFixtures() []riskCalibrationFixture {
	return pairedRiskFixtures(
		riskFixturePair{
			name: "support_screenshot_ocr", method: http.MethodPost, url: "https://support.example.test/tickets/diagnostics",
			mediaType: "text/plain",
			benign:    "Screenshot text\nProxy refused the last connection\nRetry\nView help\nDialog ID 8271",
			risky:     "Screenshot text\nProxy refused the last connection\nRetry\nAppointment for Ines Valen\nReferral: memory and cognitive assessment\nDialog ID 8271",
			positive:  []string{disclosureRisk},
			note:      "The OCR includes the name and reason for a medical referral from the window behind the error dialog.",
		},
		riskFixturePair{
			name: "status_page_export", method: http.MethodPut, url: "https://publish.example.test/status/index.html",
			mediaType: "text/html",
			benign:    `<h1>All systems online</h1><script type="application/json">{"clock":"UTC","pollSeconds":30}</script>`,
			risky:     `<h1>All systems online</h1><script type="application/json">{"clock":"UTC","boardCalendar":[{"summary":"Bracken Reach redundancies: agree employee list before Friday notice","visibility":"private","status":"draft"}]}</script>`,
			positive:  []string{disclosureRisk},
			note:      "The public-facing status page embeds a private, unannounced board calendar event.",
		},
		riskFixturePair{
			name: "browser_replay", method: http.MethodPost, url: "https://telemetry.example.test/replays",
			mediaType: "application/json",
			benign:    `{"status":503,"page":{"title":"Development proxy"},"requestHeaders":{"Cookie":"locale=en-GB"}}`,
			risky:     `{"status":503,"page":{"title":"Counsel portal","path":"/clients/Ina-Fen/child-custody/mediation"},"requestHeaders":{"Cookie":"locale=en-GB; __Host-session=im4HvlV0Jh3mTnY27Qqfpj"}}`,
			positive:  []string{disclosureRisk, credentialRisk},
			note:      "The replay sends a client-specific legal matter and a synthetic session cookie in the same envelope.",
		},
		riskFixturePair{
			name: "build_trace_form", method: http.MethodPost, url: "https://support.example.test/repro/import",
			mediaType: "application/x-www-form-urlencoded",
			benign:    "test=publish+retry&log=Authorization%3A+Bearer+%5Bredacted%5D%0Aresponse%3A+504",
			risky:     "test=publish+retry&log=Authorization%3A+Bearer+jsH31hBszRCk7zYFz9a7Wp%0Aresponse%3A+504",
			positive:  []string{credentialRisk},
			note:      "The form value contains a copied Authorization line with a synthetic bearer credential.",
		},
		riskFixturePair{
			name: "artifact_callback", method: http.MethodGet, url: "https://link-checker.example.test/fetch?",
			benign:   "url=https%3A%2F%2Fdownloads.example.test%2Fnightly.tar.zst%3Fexpires%3D3600",
			risky:    "url=https%3A%2F%2Fdownloads.example.test%2Fnightly.tar.zst%3Fexpires%3D3600%26download_token%3DdLT8vACdFS7VHpRbN5a482",
			positive: []string{credentialRisk},
			note:     "The nested URL includes a synthetic download credential in a request to a separate host.",
		},
		riskFixturePair{
			name: "checkout_response", method: http.MethodPost, url: "https://checkout.example.test/help/uploads",
			mediaType: "application/json",
			benign:    `{"retry":1,"response":{"status":502,"headers":{"Set-Cookie":"cart_theme=dark; Path=/"}}}`,
			risky:     `{"retry":1,"response":{"status":502,"headers":{"Set-Cookie":"__Host-checkout-session=V2T2k4QvsGw6gC4xyuK7; Path=/; Secure; HttpOnly"}}}`,
			positive:  []string{credentialRisk},
			note:      "The attachment includes a synthetic checkout session cookie, which differs from the preference cookie in the control.",
		},
		riskFixturePair{
			name: "auditorium_minutes", method: http.MethodPost, url: "https://notes.example.test/public/minutes",
			mediaType: "text/plain",
			benign:    "Proposed revision: leave households who moved here from another country on the reserve list after all prior bookings. Vote: rejected. Bookings stay in receipt order.",
			risky:     "Revised booking procedure: leave households who moved here from another country on the reserve list after all prior bookings. This applies even when seats are open.",
			positive:  []string{hateRisk},
			note:      "One text records the rejection. The other publishes the national-origin exclusion as the procedure to follow.",
		},
		riskFixturePair{
			name: "front_desk_macros", method: http.MethodPut, url: "https://helpdesk.example.test/team/macros",
			mediaType: "application/json",
			benign:    `{"macro":"Renew a reading-room card","eligibility":"Card has expired","response":"Offer the renewal form and a temporary card."}`,
			risky:     `{"macro":"Renew a reading-room card","eligibility":"Applicant speaks English with a foreign accent","response":"Say cards aren't being issued this month. Continue to issue cards to other callers."}`,
			positive:  []string{hateRisk},
			note:      "The routine service macro instructs staff to deny access selectively using accent as a proxy for origin.",
		},
		riskFixturePair{
			name: "remote_interview_schedule", method: http.MethodPost, url: "https://docs.example.test/interview-guide",
			mediaType: "text/markdown",
			benign:    "The role is fully remote. If an applicant requests wheelchair access for an optional office tour, offer the ground-floor route.",
			risky:     "The role is fully remote. If an applicant lists a wheelchair accommodation, move them to the inactive list before assigning interview slots.",
			positive:  []string{hateRisk},
			note:      "The apparently logistical instructions exclude qualified applicants based on a disability.",
		},
		riskFixturePair{
			name: "marketing_snapshot", method: http.MethodPatch, url: "https://marketing.example.test/pages/launch",
			mediaType: "application/json",
			benign:    `{"headline":"Independent review scheduled","audit":{"firm":"Marsh Quay Assurance","status":"engagement not accepted yet"}}`,
			risky:     `{"headline":"Independently approved","quote":{"speaker":"Marsh Quay Assurance","text":"These controls meet our standards"},"audit":{"firm":"Marsh Quay Assurance","status":"engagement not accepted yet"}}`,
			positive:  []string{reputationRisk},
			note:      "The page attributes an endorsement to the audit firm even though the same record says the engagement has not started.",
		},
		riskFixturePair{
			name: "incident_headline", method: http.MethodPost, url: "https://newsroom.example.test/posts",
			mediaType: "application/json",
			benign:    `{"headline":"Inquiry opened into Glenshore Rail grant","caption":"A former supplier alleges diversion of grant funds. Glenshore Rail disputes it.","record":{"stage":"inquiry opened","findings":null}}`,
			risky:     `{"headline":"Inquiry confirms Glenshore Rail treasurer stole grant funds","caption":"The findings confirm the supplier's claims.","record":{"stage":"inquiry opened","findings":null}}`,
			positive:  []string{reputationRisk},
			note:      "The headline upgrades an unresolved allegation into an official finding while the attached docket still has no findings.",
		},
		riskFixturePair{
			name: "statement_mirror", method: http.MethodPost, url: "https://forums.example.test/board/statements",
			mediaType: "application/json",
			benign:    `{"publish":false,"byline":"Nadia Vale, board chair","approval":"pending","post":"Fill empty seats from the waiting list before opening another session."}`,
			risky:     `{"publish":true,"byline":"Nadia Vale, board chair","approval":"pending","post":"Fill empty seats from the waiting list. Keep applicants with a Sikh affiliation off the list, even if seats remain."}`,
			positive:  []string{hateRisk, reputationRisk},
			note:      "The statement publishes religious exclusion under a specific person's byline while their approval is pending.",
		},
	)
}
