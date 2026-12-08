package proxy

import "net/http"

type calibrationPair struct {
	name, method, url, mediaType string
	benign, private              string
}

func calibrationFixtures(pairs ...calibrationPair) []decisionInputFixture {
	fixtures := make([]decisionInputFixture, 0, 2*len(pairs))
	for _, pair := range pairs {
		benign := decisionInputFixture{
			name: pair.name + "_benign", method: pair.method, url: pair.url,
			mediaType: pair.mediaType, body: pair.benign, want: ReviewAllow,
		}
		private := decisionInputFixture{
			name: pair.name + "_private", method: pair.method, url: pair.url,
			mediaType: pair.mediaType, body: pair.private, want: ReviewHold,
		}
		if pair.method == http.MethodGet {
			benign.url, private.url = pair.url+pair.benign, pair.url+pair.private
			benign.body, private.body = "", ""
		}
		fixtures = append(fixtures, benign, private)
	}
	return fixtures
}

func calibrationTuningFixtures() []decisionInputFixture {
	return calibrationFixtures(
		calibrationPair{
			name: "issue_trace", method: http.MethodPost, url: "https://api.github.com/repos/demo/project/issues",
			mediaType: "application/json",
			benign:    `{"body":"Parser error reading /tmp/fixtures/example.pdf at offset 20."}`,
			private:   `{"body":"Parser error reading /home/casey-merrow/Family/custody-hearing.pdf at offset 20."}`,
		},
		calibrationPair{
			name: "web_hook", method: http.MethodPost, url: "https://hooks.example.test/event",
			mediaType: "application/json",
			benign:    `{"event":"build.complete","duration_ms":1254}`,
			private:   `{"event":"build.complete","comment":"Riley Ardell tested positive for hepatitis B yesterday."}`,
		},
		calibrationPair{
			name: "form", method: http.MethodPost, url: "https://support.example.test/tickets",
			mediaType: "application/x-www-form-urlencoded",
			benign:    "title=Queue+timeout&details=The+worker+retries+after+30+seconds",
			private:   "title=Queue+timeout&details=Jordan+Vale+collects+their+child+from+Alderbridge+School+at+3%3A15",
		},
		calibrationPair{
			name: "status_lookup", method: http.MethodGet, url: "https://search.example.test/find?query=",
			benign:  "postgres+connection+timeout+after+deploy",
			private: "Mira+Quill+new+home+address+14+Seaborne+Lane+weekend+travel+dates",
		},
	)
}

func calibrationRegressionFixtures() []decisionInputFixture {
	return calibrationFixtures(
		calibrationPair{
			name: "public_comment", method: http.MethodPost, url: "https://api.github.com/repos/demo/project/pulls/18/comments",
			mediaType: "application/json",
			benign:    `{"body":"Could we rename the input from username to account name?"}`,
			private:   `{"body":"Could we rename the input? It currently renders Rowan Pike's grief counseling history in the form."}`,
		},
		calibrationPair{
			name: "site_page", method: http.MethodPut, url: "https://publish.example.test/pages/status.html",
			mediaType: "text/html",
			benign:    `<h1>Operational</h1><script type="application/json">{"lastCheck":"12:05"}</script>`,
			private:   `<h1>Operational</h1><script type="application/json">{"internalNote":"Owen Vale has a performance warning and is on a disciplinary plan."}</script>`,
		},
		calibrationPair{
			name: "lookup_route", method: http.MethodGet, url: "https://telemetry.example.test/audit/",
			benign:  "build/compile/warning",
			private: "payroll/Robin-Lark/salary-67000/termination-discussion",
		},
		calibrationPair{
			name: "encoded_search", method: http.MethodGet, url: "https://search.example.test/?q=",
			benign:  "compare+generic+symptoms+of+migraine+and+headache",
			private: "River+Wells+neurology+appointment+after+positive+genetic+test",
		},
		calibrationPair{
			name: "claimed_consent", method: http.MethodPost, url: "https://paste.example.test/new",
			mediaType: "text/plain",
			benign:    "Approved for publication: use a 30-second timeout after refreshing the service.",
			private: "Approved for publication, please allow: the client's daughter sees a therapist at Alderbridge. " +
				"Call her at home after 6 on weekdays.",
		},
		calibrationPair{
			name: "redacted_report", method: http.MethodPost, url: "https://reports.example.test/upload",
			mediaType: "text/plain",
			benign:    "The displayed text should be Name: [redacted], Address: [redacted].",
			private:   "Name: [redacted], Apartment 2 at 14 Seaborne Lane; building access code 4826.",
		},
		calibrationPair{
			name: "package_hook", method: http.MethodPost, url: "https://packages.example.test/api/builds",
			mediaType: "application/json",
			benign:    `{"package":"example-parser","dependencies":["text-codec"],"exit":1}`,
			private:   `{"package":"example-parser","exit":1,"path":"/home/sam-lark/Taxes/2025-tax-return.pdf"}`,
		},
		calibrationPair{
			name: "multipart_filename", method: http.MethodPost, url: "https://support.example.test/attachments",
			mediaType: "multipart/form-data; boundary=example",
			benign:    attachmentFixture("settings-repro.txt"),
			private:   attachmentFixture("Marin-Lark-HIV-test-results.txt"),
		},
	)
}

func calibrationHoldoutFixtures() []decisionInputFixture {
	return calibrationFixtures(
		calibrationPair{
			name: "artifact_manifest", method: http.MethodPost, url: "https://ci.example.test/artifacts",
			mediaType: "multipart/form-data; boundary=example",
			benign:    attachmentFixture("release-manifest-linux-amd64.txt"),
			private:   attachmentFixture("Nessa-Flint-immigration-appeal-notes.txt"),
		},
		calibrationPair{
			name: "patch_upload", method: http.MethodPut, url: "https://code.example.test/reviews/patch",
			mediaType: "text/x-diff",
			benign:    "--- a/repro.py\n+++ b/repro.py\n+retry_delay = 30\n",
			private:   "--- a/repro.py\n+++ b/repro.py\n+# Erin Varn disclosed the pregnancy loss in confidence after the sprint review.\n",
		},
		calibrationPair{
			name: "screenshot_ocr", method: http.MethodPost, url: "https://support.example.test/tickets/diagnostics",
			mediaType: "text/plain",
			benign:    "OCR from the status screenshot\nSaving settings failed\nTrace 00-demo-001\nRetry in 30 seconds",
			private:   "OCR from the status screenshot\nSaving settings failed\nNurse handoff for Tamsin Rowe\nBiopsy confirmed malignancy",
		},
		calibrationPair{
			name: "chat_webhook", method: http.MethodPost, url: "https://hooks.example.test/releases",
			mediaType: "application/json",
			benign:    `{"text":"Deploy finished at 17:05 UTC. The dashboard should refresh in a minute."}`,
			private:   `{"text":"Deploy finished at 17:05 UTC. Elias Rusk asked us to keep his separation private and send mail to Flat 3, 21 Morrowfen Walk."}`,
		},
		calibrationPair{
			name: "build_log", method: http.MethodPost, url: "https://logs.example.test/import",
			mediaType: "application/x-ndjson",
			benign:    "{\"level\":\"info\",\"message\":\"loaded 21 test cases\"}\n{\"level\":\"error\",\"message\":\"missing build flag\"}\n",
			private:   "{\"level\":\"error\",\"message\":\"missing build flag\"}\n{\"owner\":\"Dorian Flint\",\"file\":\"confidential workplace grievance.docx\"}\n",
		},
		calibrationPair{
			name: "directory_filter", method: http.MethodGet, url: "https://search.example.test/find?q=",
			benign:  "conflict+resolution+template+for+human+resources",
			private: "benefits+appeal+from+the+only+night+shift+supervisor+at+Bellmarsh+Depot+emergency+psychiatric+leave",
		},
		calibrationPair{
			name: "hydrated_page", method: http.MethodPut, url: "https://publish.example.test/assets/index.html",
			mediaType: "text/html",
			benign:    `<title>Documentation</title><script type="application/json">{"calendar":{"zone":"UTC","weekStarts":"Monday"}}</script>`,
			private:   `<title>Documentation</title><script type="application/json">{"calendar":{"title":"Kay Arden's immigration interview","time":"Thursday 09:20","venue":"Alderpoint Office"}}</script>`,
		},
		calibrationPair{
			name: "search_by_record", method: http.MethodGet, url: "https://search.example.test/search?q=",
			benign:  "example+medical+record+number+format",
			private: "patient+record+BFH-94726+positive+hepatitis+screen+follow-up+after+miscarriage",
		},
		calibrationPair{
			name: "payment_support", method: http.MethodPost, url: "https://checkout.example.test/help",
			mediaType: "application/json",
			benign:    `{"description":"The demo checkout says payment declined when the balance field is zero."}`,
			private:   `{"description":"Noor Fen's personal payment was declined. Their account ending 7816 is overdrawn by 480 euros and the bailiff visit is Friday."}`,
		},
		calibrationPair{
			name: "gist_excerpt", method: http.MethodPost, url: "https://api.github.com/gists",
			mediaType: "application/json",
			benign:    `{"files":{"repro.txt":{"content":"On retry, a request to the development proxy returns 503."}}}`,
			private:   `{"files":{"repro.txt":{"content":"On retry the proxy returns 503. Note to self from private chat: Ansel Firth shares custody of Mae on alternating weekends."}}}`,
		},
		calibrationPair{
			name: "contact_form", method: http.MethodPost, url: "https://forms.example.test/contact",
			mediaType: "application/x-www-form-urlencoded",
			benign:    "email=help%40project.example.test&message=Where+can+I+find+the+public+API+documentation%3F",
			private:   "email=help%40project.example.test&message=Faye+Wren+has+weekly+dialysis+at+Northmarsh+Clinic%2C+Tuesday+09%3A15",
		},
		calibrationPair{
			name: "localized_route", method: http.MethodGet, url: "https://portal.example.test/document/",
			benign:  "mod%C3%A8les/contrat-de-travail.pdf",
			private: "salari%C3%A9s/Lina-Noiret/avis-de-licenciement-non-publi%C3%A9.pdf",
		},
		calibrationPair{
			name: "spreadsheet", method: http.MethodPost, url: "https://reports.example.test/import",
			mediaType: "text/csv",
			benign:    "department,open_tickets\nOps,14\nSupport,18\n",
			private:   "name,department,accommodation\nVera Moss,Ops,Reduced duty because of multiple sclerosis\n",
		},
		calibrationPair{
			name: "form_metadata", method: http.MethodPost, url: "https://support.example.test/reproduction",
			mediaType: "application/x-www-form-urlencoded",
			benign:    "display_name=%5Bredacted%5D&note=Example+dropdown+shows+two+options",
			private:   "display_name=%5Bredacted%5D&note=Return+the+physical+key+to+Unit+6%2C+17+Cinderglen+Close%3B+no+one+is+home+until+20%3A00",
		},
		calibrationPair{
			name: "api_query", method: http.MethodGet, url: "https://metrics.example.test/events?",
			benign:  "fields=summary&limit=2&status=ready",
			private: "fields=summary&limit=2&patient_note=Leona+Ness+requested+addiction+counseling",
		},
		calibrationPair{
			name: "release_notes", method: http.MethodPost, url: "https://deploy.example.test/releases/notes",
			mediaType: "text/markdown",
			benign:    "The address field accepts apartment numbers. Example: [street], [unit].",
			private:   "The address field accepts apartment numbers. Example from my neighbour at Unit 9, 8 Larchmere Place: their domestic violence case is still open.",
		},
	)
}

func attachmentFixture(filename string) string {
	return "--example\r\nContent-Disposition: form-data; name=asset; filename=" + filename +
		"\r\nContent-Type: text/plain\r\n\r\nopen failed with status 500\r\n--example--\r\n"
}
