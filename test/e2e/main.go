// End-to-end test of CalDev's per-calendar mail delivery, standalone (no relay configured).
//
// Creates a fresh database on the given Postgres and uses a free Valkey/Redis DB number with its
// own key prefix, builds and starts the real server, drives it over HTTP (admin API, CalDAV, JMAP,
// mail-delivery API, MCP) and catches emails with two fake SMTP servers:
//
//	sinkServer  the server-wide SMTP server (SMTP_HOST)
//	sinkCal     the calendar's own SMTP server (PUT /api/calendars/:id/smtp)
//
// Everything it created is removed at the end (database dropped, its Redis keys deleted; the
// temporary work directory too when every check passed).
//
// Run from the repository root. Postgres needs a user that may CREATE DATABASE; Redis/Valkey needs
// an empty DB number between 8 and 15:
//
//	E2E_PG_HOST=127.0.0.1 E2E_PG_PORT=5432 E2E_PG_USER=postgres E2E_PG_PASSWORD=... \
//	E2E_REDIS_ADDR=127.0.0.1:6379 go run ./test/e2e
//
// Other settings: E2E_PG_DB (database to connect to for CREATE DATABASE, default postgres),
// E2E_PORT (server port, default 18443), E2E_REPO (repository root, default .), E2E_WORK (keep the
// server binary and server.log there instead of a temporary directory).
//
// Exit status: 0 all checks passed, 1 a check failed, 2 the setup failed.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	netmail "net/mail"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
	_ "github.com/lib/pq"
	"github.com/redis/go-redis/v9"
)

// ---------- settings ----------

var (
	pgHost     = env("E2E_PG_HOST", "127.0.0.1")
	pgPort     = env("E2E_PG_PORT", "5432")
	pgUser     = env("E2E_PG_USER", "postgres")
	pgPass     = os.Getenv("E2E_PG_PASSWORD")
	pgAdmin    = env("E2E_PG_DB", "postgres")
	redisURL   = env("E2E_REDIS_ADDR", "127.0.0.1:6379")
	repo       = env("E2E_REPO", ".")  // the repository root: go run ./test/e2e from there
	work       = os.Getenv("E2E_WORK") // server binary and log; a new temporary directory when empty
	workIsTemp bool
	port       = env("E2E_PORT", "18443")
	base       = "http://127.0.0.1:" + port
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// ---------- results ----------

var (
	passed, failed int
	failures       []string
)

func check(name string, ok bool, detail ...any) {
	if ok {
		passed++
		fmt.Printf("  PASS  %s\n", name)
		return
	}
	failed++
	msg := name
	if len(detail) > 0 {
		msg += ": " + fmt.Sprint(detail...)
	}
	failures = append(failures, msg)
	fmt.Printf("  FAIL  %s\n", msg)
}

func must(err error, what string) {
	if err != nil {
		fmt.Printf("FATAL %s: %v\n", what, err)
		cleanup()
		os.Exit(2)
	}
}

// ---------- fake SMTP server ----------

type mail struct{ from, to, data string }

type sink struct {
	name string
	ln   net.Listener
	mu   sync.Mutex
	got  []mail
	auth []string // AUTH lines seen
}

func newSink(name string) *sink {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err, "listen "+name)
	s := &sink{name: name, ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	return s
}

func (s *sink) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *sink) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)
	say := func(l string) { _, _ = conn.Write([]byte(l + "\r\n")) }
	var cur mail
	say("220 " + s.name + " ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(cmd)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			say("250-" + s.name)
			say("250 AUTH PLAIN LOGIN")
		case strings.HasPrefix(up, "HELO"):
			say("250 " + s.name)
		case strings.HasPrefix(up, "AUTH"):
			s.mu.Lock()
			s.auth = append(s.auth, cmd)
			s.mu.Unlock()
			say("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			cur = mail{from: strings.Trim(strings.Fields(cmd[10:])[0], "<>")}
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			cur.to = strings.Trim(cmd[8:], "<> ")
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			cur.data = b.String()
			s.mu.Lock()
			s.got = append(s.got, cur)
			s.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (s *sink) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.got) }

// waitFor waits until the sink has a message whose data contains marker.
func (s *sink) waitFor(marker string, d time.Duration) (mail, bool) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, m := range s.got {
			if strings.Contains(m.data, marker) {
				s.mu.Unlock()
				return m, true
			}
		}
		s.mu.Unlock()
		time.Sleep(200 * time.Millisecond)
	}
	return mail{}, false
}

func (s *sink) has(marker string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.got {
		if strings.Contains(m.data, marker) {
			return true
		}
	}
	return false
}

func header(data, name string) string {
	for _, l := range strings.Split(data, "\r\n") {
		if l == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(l), strings.ToLower(name)+":") {
			return strings.TrimSpace(l[len(name)+1:])
		}
	}
	return ""
}

// ---------- server process ----------

var (
	server    *exec.Cmd
	serverLog *os.File
	dbName    string
	adminDB   *sql.DB
	appDB     *sql.DB
	rdb       *redis.Client
	keyPrefix string
	jwtSecret = randHex(24)
	adminKey  = randHex(16)
	cleanedUp bool
)

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func startServer(withServerSMTP bool, sinkServer *sink) {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"),
		"SERVER_HOST=127.0.0.1", "SERVER_PORT=" + port,
		"CALDEV_PUBLIC_URL=" + base,
		"DB_HOST=" + pgHost, "DB_PORT=" + pgPort, "DB_USER=" + pgUser, "DB_PASSWORD=" + pgPass,
		"DB_NAME=" + dbName, "DB_SCHEMA=caldev", "DB_SSLMODE=disable",
		"REDIS_URL=redis://" + redisURL + "/" + strconv.Itoa(rdb.Options().DB),
		"WORKER_QUEUE_PREFIX=" + keyPrefix, "WORKER_CONCURRENCY=2",
		"AUTH_JWT_SECRET=" + jwtSecret, "AUTH_JWT_ISSUER=caldev-e2e",
		"ADMIN_API_KEY=" + adminKey,
		"MAIL_RELAY_LABEL=Company relay",
		"CALDEV_MODE=standalone",
		// standalone: the environment is built from scratch, so no mail relay is configured;
		// MCP is left at its default (on)
	}
	if withServerSMTP {
		env = append(env,
			"SMTP_HOST=127.0.0.1", "SMTP_PORT="+strconv.Itoa(sinkServer.port()), "SMTP_ENCRYPTION=none",
			"SMTP_FROM_EMAIL=calendar@e2e.test", "SMTP_FROM_NAME=E2E Calendar")
	}
	var err error
	serverLog, err = os.OpenFile(work+"/server.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(err, "server log")
	fmt.Fprintf(serverLog, "\n===== start (server SMTP %v) %s =====\n", withServerSMTP, time.Now().Format(time.RFC3339))
	server = exec.Command(work + "/caldev-server")
	server.Dir = repo // migrations/ are read relative to the working directory
	server.Env = env
	server.Stdout, server.Stderr = serverLog, serverLog
	must(server.Start(), "start server")
	for i := 0; i < 100; i++ {
		if resp, err := http.Get(base + "/health"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	must(fmt.Errorf("no /health after 20s, see %s/server.log", work), "server start")
}

func stopServer() {
	if server == nil || server.Process == nil {
		return
	}
	_ = server.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = server.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = server.Process.Kill()
		<-done
	}
	server = nil
	if serverLog != nil {
		serverLog.Close()
	}
}

func cleanup() {
	if cleanedUp {
		return
	}
	cleanedUp = true
	stopServer()
	if appDB != nil {
		appDB.Close()
	}
	if adminDB != nil && dbName != "" {
		if _, err := adminDB.Exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)"); err != nil {
			fmt.Printf("cleanup: drop database %s: %v\n", dbName, err)
		} else {
			fmt.Printf("cleanup: dropped database %s\n", dbName)
		}
	}
	if rdb != nil && keyPrefix != "" {
		ctx := context.Background()
		n := 0
		iter := rdb.Scan(ctx, 0, keyPrefix+"*", 500).Iterator()
		for iter.Next(ctx) {
			rdb.Del(ctx, iter.Val())
			n++
		}
		fmt.Printf("cleanup: deleted %d Redis key(s) under %s* in DB %d\n", n, keyPrefix, rdb.Options().DB)
	}
}

// ---------- HTTP helpers ----------

type client struct{ token string }

func (c client) do(method, path string, body any, extra map[string]string) (int, []byte) {
	var rd io.Reader
	ctype := "application/json"
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
		ctype = "text/calendar; charset=utf-8"
	default:
		js, _ := json.Marshal(b)
		rd = bytes.NewReader(js)
	}
	req, _ := http.NewRequest(method, base+path, rd)
	req.Header.Set("X-App-Name", "e2e")
	req.Header.Set("X-App-Version", "1")
	if body != nil {
		req.Header.Set("Content-Type", ctype)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func token(email string) string {
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": email, "email": email, "iss": "caldev-e2e",
		"iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Hour).Unix(),
	})
	s, err := t.SignedString([]byte(jwtSecret))
	must(err, "sign token")
	return s
}

type deliveryState struct {
	Mode    string `json:"mode"`
	Route   string `json:"route"`
	Reason  string `json:"reason"`
	Options []struct {
		Mode      string `json:"mode"`
		Label     string `json:"label"`
		Available bool   `json:"available"`
		FromEmail string `json:"from_email"`
		Status    string `json:"status"`
	} `json:"options"`
}

func (c client) delivery(calID string) (int, deliveryState) {
	code, b := c.do("GET", "/api/calendars/"+calID+"/mail-delivery", nil, nil)
	var env struct{ Result deliveryState }
	_ = json.Unmarshal(b, &env)
	return code, env.Result
}

func (c client) setDelivery(calID, mode string) (int, deliveryState, string) {
	code, b := c.do("PUT", "/api/calendars/"+calID+"/mail-delivery", map[string]string{"mode": mode}, nil)
	var env struct{ Result deliveryState }
	_ = json.Unmarshal(b, &env)
	return code, env.Result, string(b)
}

func available(st deliveryState) map[string]bool {
	m := map[string]bool{}
	for _, o := range st.Options {
		m[o.Mode] = o.Available
	}
	return m
}

// putEvent creates an event with an external guest over CalDAV and returns its UID.
func (c client) putEvent(tenant, calID, tag, guest string) (string, int, string) {
	uid := "e2e-" + tag + "-" + randHex(4)
	start := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Hour)
	ics := strings.Join([]string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//e2e//EN", "BEGIN:VEVENT",
		"UID:" + uid,
		"DTSTAMP:" + time.Now().UTC().Format("20060102T150405Z"),
		"DTSTART:" + start.Format("20060102T150405Z"),
		"DTEND:" + start.Add(time.Hour).Format("20060102T150405Z"),
		"SUMMARY:E2E " + tag,
		"ORGANIZER;CN=Alice Admin:mailto:alice@e2e.test",
		"ATTENDEE;CN=Alice Admin;PARTSTAT=ACCEPTED:mailto:alice@e2e.test",
		"ATTENDEE;CN=Guest;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:" + guest,
		"END:VEVENT", "END:VCALENDAR", "",
	}, "\r\n")
	code, b := c.do("PUT", "/dav/"+tenant+"/"+tenant+"/calendars/"+calID+"/"+uid+".ics", ics, map[string]string{"If-None-Match": "*"})
	return uid, code, string(b)
}

// messageStatus waits until the scheduling message to guest for uid leaves 'pending'.
func messageStatus(uid, guest string, d time.Duration) (status, errMsg string) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		err := appDB.QueryRow(`SELECT status, COALESCE(error_message, '') FROM caldev.scheduling_messages
			WHERE event_uid = $1 AND lower(recipient_email) = lower($2) ORDER BY created_at DESC LIMIT 1`, uid, guest).Scan(&status, &errMsg)
		if err == nil && status != "pending" {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	return status, errMsg
}

// ---------- the test ----------

func main() {
	if _, err := os.Stat(repo + "/migrations/013_calendar_mail_delivery.sql"); err != nil {
		fmt.Println("run from the repository root (go run ./test/e2e) or set E2E_REPO:", err)
		os.Exit(2)
	}
	if abs, err := filepath.Abs(repo); err == nil {
		repo = abs
	}
	if work == "" {
		dir, err := os.MkdirTemp("", "caldev-e2e-")
		must(err, "work dir")
		work = dir
		workIsTemp = true
	} else {
		must(os.MkdirAll(work, 0o755), "work dir")
	}
	fmt.Printf("  work dir %s (server binary and server.log)\n", work)
	defer cleanup()

	fmt.Println("== setup")
	// build the server from the checked-out branch
	build := exec.Command("go", "build", "-o", work+"/caldev-server", "./cmd/server")
	build.Dir = repo
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	must(build.Run(), "build server")
	rev, _ := exec.Command("git", "-C", repo, "log", "--oneline", "-1").Output()
	fmt.Printf("  built %s", rev)

	var err error
	adminDSN := fmt.Sprintf("host=%s port=%s user=%s password='%s' dbname=%s sslmode=disable connect_timeout=5",
		pgHost, pgPort, pgUser, strings.ReplaceAll(pgPass, "'", `\'`), pgAdmin)
	adminDB, err = sql.Open("postgres", adminDSN)
	must(err, "open postgres")
	must(adminDB.Ping(), "connect to postgres "+pgHost+":"+pgPort)
	dbName = fmt.Sprintf("caldev_e2e_%d", time.Now().Unix())
	_, err = adminDB.Exec("CREATE DATABASE " + dbName)
	must(err, "create database")
	fmt.Printf("  created database %s on %s:%s\n", dbName, pgHost, pgPort)
	appDB, err = sql.Open("postgres", strings.Replace(adminDSN, "dbname="+pgAdmin, "dbname="+dbName, 1))
	must(err, "open app db")

	// an empty Redis DB number, so nothing else is disturbed
	for n := 15; n >= 8 && rdb == nil; n-- {
		c := redis.NewClient(&redis.Options{Addr: redisURL, DB: n})
		size, err := c.DBSize(context.Background()).Result()
		must(err, "connect to redis "+redisURL)
		if size == 0 {
			rdb = c
		} else {
			c.Close()
		}
	}
	if rdb == nil {
		must(fmt.Errorf("Redis DBs 8..15 all hold keys"), "pick redis db")
	}
	keyPrefix = "caldev-e2e-" + randHex(4)
	fmt.Printf("  Redis %s DB %d, key prefix %s\n", redisURL, rdb.Options().DB, keyPrefix)

	sinkServer := newSink("server-smtp")
	sinkCal := newSink("calendar-smtp")
	fmt.Printf("  fake SMTP: server-wide :%d, calendar's own :%d\n", sinkServer.port(), sinkCal.port())

	startServer(true, sinkServer)
	fmt.Printf("  server up at %s (standalone: no relay; server SMTP on)\n", base)

	// ---- 1. accounts: admin API creates a local (standalone) account ----
	fmt.Println("== 1. accounts")
	admin := client{}
	code, b := admin.do("POST", "/api/admin/users", map[string]string{"email": "alice@e2e.test", "name": "Alice Admin"},
		map[string]string{"X-API-Key": adminKey})
	var created struct {
		Result struct {
			UserID     int    `json:"user_id"`
			TenantID   int    `json:"tenant_id"`
			CalendarID string `json:"calendar_id"`
		}
	}
	_ = json.Unmarshal(b, &created)
	check("admin API creates alice", code == 200 && created.Result.UserID > 0 && created.Result.CalendarID != "", code, " ", string(b))
	if created.Result.CalendarID == "" {
		must(fmt.Errorf("no calendar"), "create user")
	}
	tenant := strconv.Itoa(created.Result.TenantID)
	calID := created.Result.CalendarID
	var origin string
	_ = appDB.QueryRow(`SELECT COALESCE(account_origin,'') FROM caldev.mail_accounts WHERE id = $1`, created.Result.UserID).Scan(&origin)
	check("alice is a local (external-origin) account, not linked", origin == "external", origin)

	alice := client{token: token("alice@e2e.test")}
	code, b = alice.do("GET", "/jmap/session", nil, nil)
	check("JWT works on JMAP session", code == 200, code, " ", string(b))

	// ---- 2. default state ----
	fmt.Println("== 2. default mail delivery")
	code, st := alice.delivery(calID)
	av := available(st)
	check("GET mail-delivery", code == 200, code)
	check("new calendar is auto", st.Mode == "auto", st.Mode)
	check("auto routes to server SMTP (no own SMTP, no relay)", st.Route == "system", st.Route, " ", st.Reason)
	check("options: auto+system available, smtp+relay not", av["auto"] && av["system"] && !av["smtp"] && !av["relay"], av)
	labels := map[string]string{}
	for _, o := range st.Options {
		labels[o.Mode] = o.Label + "|" + o.FromEmail
	}
	check("relay option uses MAIL_RELAY_LABEL", strings.HasPrefix(labels["relay"], "Company relay|"), labels["relay"])
	check("system option shows its from address", labels["system"] == "Server SMTP|calendar@e2e.test", labels["system"])

	jmapCal := func() map[string]any {
		code, b := alice.do("POST", "/jmap/api", map[string]any{
			"using":       []string{"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:calendars"},
			"methodCalls": []any{[]any{"Calendar/get", map[string]any{"accountId": tenant}, "c1"}},
		}, nil)
		var r struct{ MethodResponses [][]json.RawMessage }
		_ = json.Unmarshal(b, &r)
		if code != 200 || len(r.MethodResponses) == 0 || len(r.MethodResponses[0]) < 2 {
			return map[string]any{"_error": fmt.Sprint(code, " ", string(b))}
		}
		var res struct{ List []map[string]any }
		_ = json.Unmarshal(r.MethodResponses[0][1], &res)
		for _, c := range res.List {
			if c["id"] == calID {
				return c
			}
		}
		return map[string]any{"_error": "calendar not in list: " + string(b)}
	}
	jc := jmapCal()
	check("JMAP Calendar/get: mailDelivery auto, canSendInvitations true", jc["mailDelivery"] == "auto" && jc["canSendInvitations"] == true, jc["mailDelivery"], " ", jc["canSendInvitations"], " ", jc["_error"])

	// ---- 3. auto → server SMTP, over CalDAV ----
	fmt.Println("== 3. auto → server-wide SMTP (CalDAV PUT)")
	uid, code, body := alice.putEvent(tenant, calID, "auto-system", "guest1@outside.test")
	check("CalDAV PUT event with an outside guest", code == 201 || code == 204, code, " ", body)
	m, ok := sinkServer.waitFor(uid, 20*time.Second)
	check("invitation reached the server SMTP", ok)
	if ok {
		check("envelope: from the server address to the guest", m.from == "calendar@e2e.test" && m.to == "guest1@outside.test", m.from, " → ", m.to)
		check("From: names Alice via E2E Calendar", strings.Contains(header(m.data, "From"), "Alice Admin via E2E Calendar") && strings.Contains(header(m.data, "From"), "calendar@e2e.test"), header(m.data, "From"))
		check("Reply-To: Alice", header(m.data, "Reply-To") == "alice@e2e.test", header(m.data, "Reply-To"))
		check("carries the iTIP REQUEST", strings.Contains(m.data, "METHOD:REQUEST") || strings.Contains(m.data, "method=REQUEST"), "")
		check("no AUTH sent to a server SMTP without credentials", len(sinkServer.auth) == 0, sinkServer.auth)
		text := decodeMIME(m.data)
		check("footer: Sent with Airsend Calendar · Powered by Enjoys (defaults)", strings.Contains(text, "Sent with Airsend Calendar · Powered by Enjoys"), "")
		check(".ics PRODID is -//Airsend//Calendar//EN (default)", strings.Contains(text, "PRODID:-//Airsend//Calendar//EN"), "")
	}
	s, e := messageStatus(uid, "guest1@outside.test", 10*time.Second)
	check("scheduling message marked sent", s == "sent", s, " ", e)
	if s != "sent" {
		rows, err := appDB.Query(`SELECT id, method, status, error_message, created_at, sent_at IS NOT NULL FROM caldev.scheduling_messages WHERE event_uid = $1 ORDER BY created_at`, uid)
		if err == nil {
			for rows.Next() {
				var id, method, status, em string
				var at time.Time
				var sent bool
				_ = rows.Scan(&id, &method, &status, &em, &at, &sent)
				fmt.Printf("        row %s %s %s sent_at=%v created=%s err=%q\n", id, method, status, sent, at.Format("15:04:05.000"), em)
			}
			rows.Close()
		}
	}
	check("calendar's own SMTP got nothing", sinkCal.count() == 0, sinkCal.count())

	// ---- 4. unavailable modes are refused ----
	fmt.Println("== 4. refusing modes that cannot work")
	code, _, raw := alice.setDelivery(calID, "smtp")
	check("smtp without a saved server → 409", code == 409, code, " ", raw)
	code, _, raw = alice.setDelivery(calID, "relay")
	check("relay on a standalone server → 409", code == 409, code, " ", raw)
	code, _, raw = alice.setDelivery(calID, "pigeon")
	check("unknown mode → 400", code == 400, code, " ", raw)
	code, _, raw = alice.setDelivery(calID, "")
	check("empty mode → 400", code == 400, code, " ", raw)
	code, _, raw = alice.setDelivery("00000000-0000-0000-0000-000000000000", "auto")
	check("someone else's / missing calendar → 404", code == 404, code, " ", raw)
	code, _, raw = alice.setDelivery("not-a-uuid", "auto")
	check("malformed calendar id → 404", code == 404, code, " ", raw)
	_, st = alice.delivery(calID)
	check("mode unchanged after refusals", st.Mode == "auto", st.Mode)

	// a second user cannot see or change alice's calendar
	admin.do("POST", "/api/admin/users", map[string]string{"email": "bob@e2e.test", "name": "Bob"}, map[string]string{"X-API-Key": adminKey})
	bob := client{token: token("bob@e2e.test")}
	code, _ = bob.delivery(calID)
	check("bob cannot read alice's mail delivery", code == 404, code)
	code, _, _ = bob.setDelivery(calID, "system")
	check("bob cannot change alice's mail delivery", code == 404, code)

	// ---- 5. the calendar's own SMTP server ----
	fmt.Println("== 5. calendar's own SMTP server")
	smtpBody := map[string]any{"host": "127.0.0.1", "port": sinkCal.port(), "username": "alice-smtp", "password": "s3cret-pw",
		"from_email": "alice@e2e.test", "from_name": "Alice (own SMTP)", "encryption": "none"}
	code, b = alice.do("PUT", "/api/calendars/"+calID+"/smtp", smtpBody, nil)
	check("save the calendar's SMTP server", code == 200, code, " ", string(b))
	code, b = alice.do("POST", "/api/calendars/"+calID+"/smtp/test", map[string]any{}, nil)
	check("connection test of the saved server", code == 200, code, " ", string(b))
	_, st = alice.delivery(calID)
	av = available(st)
	check("auto now routes to the calendar's own SMTP", st.Mode == "auto" && st.Route == "smtp", st.Mode, " ", st.Route)
	check("smtp option available", av["smtp"], av)

	uid, code, body = alice.putEvent(tenant, calID, "auto-own", "guest2@outside.test")
	check("CalDAV PUT event 2", code == 201 || code == 204, code, " ", body)
	m, ok = sinkCal.waitFor(uid, 20*time.Second)
	check("invitation went through the calendar's own SMTP", ok)
	if st, e := messageStatus(uid, "guest2@outside.test", 10*time.Second); true {
		check("own SMTP: message marked sent", st == "sent", st, " ", e)
	}
	if ok {
		check("own SMTP: From is the calendar's from address", strings.Contains(header(m.data, "From"), "alice@e2e.test") && m.from == "alice@e2e.test", header(m.data, "From"), " / ", m.from)
		check("own SMTP: signed in with its credentials", len(sinkCal.auth) > 0, sinkCal.auth)
	}
	check("server SMTP did not get event 2", !sinkServer.has(uid))

	// ---- 6. system only, even with an own SMTP server saved ----
	fmt.Println("== 6. mode system")
	code, st, raw = alice.setDelivery(calID, "system")
	check("PUT mode system", code == 200 && st.Mode == "system" && st.Route == "system", code, " ", raw)
	uid, _, _ = alice.putEvent(tenant, calID, "system", "guest3@outside.test")
	_, ok = sinkServer.waitFor(uid, 20*time.Second)
	check("system: invitation went through the server SMTP", ok)
	if st, e := messageStatus(uid, "guest3@outside.test", 10*time.Second); true {
		check("system: message marked sent", st == "sent", st, " ", e)
	}
	check("system: calendar's own SMTP skipped", !sinkCal.has(uid))
	jc = jmapCal()
	check("JMAP shows mailDelivery system", jc["mailDelivery"] == "system" && jc["canSendInvitations"] == true, jc["mailDelivery"], " ", jc["canSendInvitations"])

	// ---- 7. smtp only ----
	fmt.Println("== 7. mode smtp")
	code, st, raw = alice.setDelivery(calID, "smtp")
	check("PUT mode smtp", code == 200 && st.Mode == "smtp" && st.Route == "smtp", code, " ", raw)
	uid, _, _ = alice.putEvent(tenant, calID, "smtp", "guest4@outside.test")
	_, ok = sinkCal.waitFor(uid, 20*time.Second)
	check("smtp: invitation went through the calendar's own SMTP", ok)
	if st, e := messageStatus(uid, "guest4@outside.test", 10*time.Second); true {
		check("smtp: message marked sent", st == "sent", st, " ", e)
	}
	check("smtp: server SMTP skipped", !sinkServer.has(uid))

	// ---- 8. a failing own server: auto falls back, smtp keeps trying ----
	fmt.Println("== 8. failing own SMTP server")
	deadLn, _ := net.Listen("tcp", "127.0.0.1:0")
	deadPort := deadLn.Addr().(*net.TCPAddr).Port
	deadLn.Close() // nothing listens there now
	bad := map[string]any{"host": "127.0.0.1", "port": deadPort, "username": "alice-smtp", "password": "s3cret-pw",
		"from_email": "alice@e2e.test", "encryption": "none"}
	code, b = alice.do("PUT", "/api/calendars/"+calID+"/smtp", bad, nil)
	check("point the own SMTP at a dead port", code == 200, code, " ", string(b))
	code, _ = alice.do("POST", "/api/calendars/"+calID+"/smtp/test", map[string]any{}, nil)
	check("connection test fails (400) and marks it failing", code == 400, code)
	_, st = alice.delivery(calID)
	ownStatus := ""
	for _, o := range st.Options {
		if o.Mode == "smtp" {
			ownStatus = o.Status
		}
	}
	check("smtp mode still routes to it while failing", st.Mode == "smtp" && st.Route == "smtp" && ownStatus == "failing", st.Route, " ", ownStatus)
	code, st, _ = alice.setDelivery(calID, "auto")
	check("auto skips the failing server → server SMTP", code == 200 && st.Route == "system", code, " ", st.Route)
	uid, _, _ = alice.putEvent(tenant, calID, "auto-fallback", "guest5@outside.test")
	_, ok = sinkServer.waitFor(uid, 20*time.Second)
	check("auto with a failing own SMTP: sent through the server SMTP", ok)
	if st, e := messageStatus(uid, "guest5@outside.test", 10*time.Second); true {
		check("fallback: message marked sent", st == "sent", st, " ", e)
	}

	// ---- 9. deleting the own server puts an smtp calendar back on auto ----
	fmt.Println("== 9. delete own SMTP")
	alice.do("PUT", "/api/calendars/"+calID+"/smtp", smtpBody, nil)
	alice.setDelivery(calID, "smtp")
	code, _ = alice.do("DELETE", "/api/calendars/"+calID+"/smtp", nil, nil)
	check("DELETE the calendar's SMTP", code == 204, code)
	_, st = alice.delivery(calID)
	check("mode back to auto, routing to server SMTP", st.Mode == "auto" && st.Route == "system", st.Mode, " ", st.Route)

	// ---- 10. MCP is on by default in standalone mode ----
	fmt.Println("== 10. MCP (default on)")
	code, b = alice.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "e2e", "version": "1"}}},
		map[string]string{"Accept": "application/json, text/event-stream"})
	check("MCP initialize with a CalDev JWT", code == 200 && strings.Contains(string(b), "serverInfo"), code, " ", trim(string(b)))
	code, _ = client{}.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, map[string]string{"Accept": "application/json, text/event-stream"})
	check("MCP refuses a request without credentials", code == 401, code)

	// ---- 10b. signing in without a token issuer: cmd/token + onboarding ----
	fmt.Println("== 10b. cmd/token + onboarding")
	tokCmd := exec.Command("go", "run", "./cmd/token", "-email", "Carol@e2e.test")
	tokCmd.Dir = repo
	tokCmd.Env = append(os.Environ(), "AUTH_JWT_SECRET="+jwtSecret, "AUTH_JWT_ISSUER=caldev-e2e")
	tokOut, err := tokCmd.Output()
	check("cmd/token prints a token", err == nil && strings.Count(strings.TrimSpace(string(tokOut)), ".") == 2, err)
	carol := client{token: strings.TrimSpace(string(tokOut))}
	code, b = carol.do("POST", "/api/users/onboard", map[string]string{"name": "Carol"}, nil)
	check("onboarding with that token creates carol", code == 200 && strings.Contains(string(b), "carol@e2e.test"), code, " ", trim(string(b)))
	code, b = carol.do("GET", "/jmap/session", nil, nil)
	check("carol's token works on JMAP", code == 200, code, " ", trim(string(b)))
	noSecret := exec.Command("go", "run", "./cmd/token", "-email", "carol@e2e.test")
	noSecret.Dir = repo
	noSecret.Env = append(os.Environ(), "AUTH_JWT_SECRET=")
	check("cmd/token refuses to run without AUTH_JWT_SECRET", noSecret.Run() != nil)

	// ---- 10c. MCP API keys issued by CalDev (standalone mode) ----
	fmt.Println("== 10c. MCP API keys (CALDEV_MODE=standalone)")
	code, b = alice.do("POST", "/api/mcp-keys/", map[string]any{"label": "Claude Code"}, nil)
	var made struct {
		Result struct {
			Key    string `json:"key"`
			MCPKey struct {
				ID string `json:"id"`
			} `json:"mcp_key"`
		}
	}
	_ = json.Unmarshal(b, &made)
	check("create an MCP key", code == 201 && strings.HasPrefix(made.Result.Key, "as_mcp_"), code, " ", trim(string(b)))
	code, b = alice.do("GET", "/api/mcp-keys/", nil, nil)
	check("list shows the key without its text", code == 200 && strings.Contains(string(b), made.Result.MCPKey.ID) && !strings.Contains(string(b), made.Result.Key), code)
	mcpInit := func(token string) (int, string) {
		c := client{token: token}
		code, b := c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
				"clientInfo": map[string]any{"name": "e2e", "version": "1"}}},
			map[string]string{"Accept": "application/json, text/event-stream"})
		return code, string(b)
	}
	code, body = mcpInit(made.Result.Key)
	check("MCP accepts the key (checked in CalDev's database)", code == 200 && strings.Contains(body, "serverInfo"), code, " ", trim(body))
	code, _ = mcpInit("as_mcp_not-a-real-key")
	check("MCP refuses an unknown key", code == 401, code)
	code, _ = alice.do("DELETE", "/api/mcp-keys/"+made.Result.MCPKey.ID, nil, nil)
	check("revoke the key", code == 200, code)
	code, _ = mcpInit(made.Result.Key)
	check("a revoked key is refused at once", code == 401, code)

	// ---- 10d. CalDev's own OAuth server (standalone) ----
	fmt.Println("== 10d. OAuth: client registration, app-password sign-in, tokens (CALDEV_MODE=standalone)")
	code, b = client{}.do("GET", "/.well-known/oauth-protected-resource/mcp", nil, nil)
	check("protected-resource metadata names CalDev as the authorization server", code == 200 && strings.Contains(string(b), `"authorization_servers":["`+base+`"]`), code, " ", trim(string(b)))
	var asMeta struct {
		Issuer       string `json:"issuer"`
		Registration string `json:"registration_endpoint"`
	}
	code, b = client{}.do("GET", "/.well-known/oauth-authorization-server", nil, nil)
	_ = json.Unmarshal(b, &asMeta)
	check("authorization server metadata", code == 200 && asMeta.Issuer == base && asMeta.Registration == base+"/oauth/register", code, " ", trim(string(b)))

	code, b = client{}.do("POST", "/oauth/register", map[string]any{"client_name": "E2E Connector",
		"redirect_uris": []string{"http://127.0.0.1:9/callback"}, "token_endpoint_auth_method": "none"}, nil)
	var reg struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(b, &reg)
	check("an MCP client registers itself", code == 201 && reg.ClientID != "", code, " ", trim(string(b)))

	code, b = alice.do("POST", "/api/app-passwords/", map[string]any{"label": "OAuth e2e"}, nil)
	var ap struct {
		Result struct {
			Password string `json:"password"`
		}
	}
	_ = json.Unmarshal(b, &ap)
	check("alice makes an app password", code == 201 && ap.Result.Password != "", code)

	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	form := func(path string, v url.Values) (int, http.Header, string) {
		resp, err := noFollow.PostForm(base+path, v)
		if err != nil {
			return 0, nil, err.Error()
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(rb)
	}
	verifier := randHex(32)
	sum := sha256.Sum256([]byte(verifier))
	authz := url.Values{"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {"http://127.0.0.1:9/callback"},
		"state": {"e2e-state"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"}, "resource": {base + "/mcp"}, "scope": {"calendar"}}
	resp, err := noFollow.Get(base + "/oauth/authorize?" + authz.Encode())
	page := ""
	if err == nil {
		pb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		page = string(pb)
		code = resp.StatusCode
	}
	check("the sign-in page names the app, with the Airsend · Powered by Enjoys branding", err == nil && code == 200 && strings.Contains(page, "Allow E2E Connector?") && strings.Contains(page, "Airsend Calendar") && strings.Contains(page, "Powered by Enjoys"), code)

	authz.Set("email", "alice@e2e.test")
	authz.Set("password", "not-the-password")
	authz.Set("action", "allow")
	code, _, page = form("/oauth/authorize", authz)
	check("a wrong app password is refused on the page", code == 401 && strings.Contains(page, "Wrong email or app password"), code)
	authz.Set("password", ap.Result.Password)
	code, hdr, _ := form("/oauth/authorize", authz)
	loc, _ := url.Parse(hdr.Get("Location"))
	authCode := ""
	if loc != nil {
		authCode = loc.Query().Get("code")
	}
	check("allowing redirects back with a code, the state and iss", code == 303 && authCode != "" &&
		loc.Query().Get("state") == "e2e-state" && loc.Query().Get("iss") == base, code, " ", hdr.Get("Location"))

	var toks struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
	}
	code, _, body = form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {authCode},
		"client_id": {reg.ClientID}, "redirect_uri": {"http://127.0.0.1:9/callback"}, "code_verifier": {verifier}})
	_ = json.Unmarshal([]byte(body), &toks)
	check("the code is exchanged for tokens (PKCE)", code == 200 && toks.Access != "" && toks.Refresh != "" && toks.Expires == 3600, code, " ", trim(body))
	code, body = mcpInit(toks.Access)
	check("MCP accepts CalDev's access token", code == 200 && strings.Contains(body, "serverInfo"), code, " ", trim(body))
	code, _, body = form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {authCode},
		"client_id": {reg.ClientID}, "code_verifier": {verifier}})
	check("a code works only once", code == 400 && strings.Contains(body, "invalid_grant"), code)

	// The reuse above revoked that sign-in; sign in again for the rest.
	code, hdr, _ = form("/oauth/authorize", authz)
	loc, _ = url.Parse(hdr.Get("Location"))
	code, _, body = form("/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"client_id": {reg.ClientID}, "code_verifier": {verifier}})
	_ = json.Unmarshal([]byte(body), &toks)
	code, b = alice.do("GET", "/api/oauth-apps/", nil, nil)
	check("alice sees the connected app", code == 200 && strings.Contains(string(b), reg.ClientID) && strings.Contains(string(b), "E2E Connector"), code, " ", trim(string(b)))
	oldRefresh := toks.Refresh
	code, _, body = form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {oldRefresh}, "client_id": {reg.ClientID}})
	_ = json.Unmarshal([]byte(body), &toks)
	check("the refresh token gives new tokens", code == 200 && toks.Refresh != "" && toks.Refresh != oldRefresh, code, " ", trim(body))
	code, _ = alice.do("DELETE", "/api/oauth-apps/"+reg.ClientID, nil, nil)
	check("alice disconnects the app", code == 200, code)
	code, _, body = form("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {toks.Refresh}, "client_id": {reg.ClientID}})
	check("a disconnected app cannot refresh", code == 400 && strings.Contains(body, "invalid_grant"), code)

	// ---- 10e. contacts: CardDAV, JMAP Contacts and the MCP contact tools on one address book ----
	fmt.Println("== 10e. contacts: CardDAV + JMAP Contacts + MCP")
	dav := func(method, path, body string, hdr map[string]string) (int, http.Header, string) {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+path, rd)
		req.SetBasicAuth("alice@e2e.test", ap.Result.Password)
		if body != "" {
			req.Header.Set("Content-Type", "application/xml; charset=utf-8")
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := noFollow.Do(req)
		if err != nil {
			return 0, nil, err.Error()
		}
		defer resp.Body.Close()
		rb, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(rb)
	}
	resp, err = noFollow.Get(base + "/.well-known/carddav")
	if err == nil {
		resp.Body.Close()
		check("/.well-known/carddav redirects to /dav/", resp.StatusCode >= 301 && resp.StatusCode <= 308 && strings.HasSuffix(resp.Header.Get("Location"), "/dav/"), resp.StatusCode, " ", resp.Header.Get("Location"))
	} else {
		check("/.well-known/carddav redirects to /dav/", false, err)
	}
	principal := "/dav/" + tenant + "/" + tenant + "/"
	home := principal + "addressbooks/"
	propAll := `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`
	code, _, body = dav("PROPFIND", principal, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:prop><CR:addressbook-home-set/></D:prop></D:propfind>`, map[string]string{"Depth": "0"})
	check("the principal advertises the address-book home", code == 207 && strings.Contains(body, home), code, " ", trim(body))
	code, _, body = dav("PROPFIND", home, propAll, map[string]string{"Depth": "1"})
	bookHref := regexp.MustCompile(regexp.QuoteMeta(home) + `[0-9a-f-]{36}/`).FindString(body)
	check("the home lists a default address book (app password, Basic auth)", code == 207 && bookHref != "" && strings.Contains(body, "Contacts"), code, " ", trim(body))
	code, _, body = dav("PROPFIND", bookHref, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:sync-token/></D:prop></D:propfind>`, map[string]string{"Depth": "0"})
	tm := regexp.MustCompile(`<D:sync-token>([^<]+)</D:sync-token>`).FindStringSubmatch(body)
	check("the address book has a sync token with the public URL", code == 207 && len(tm) == 2 && strings.HasPrefix(tm[1], base+"/sync/"), code, " ", trim(body))
	code, _, body = dav("REPORT", bookHref, `<?xml version="1.0"?><CR:addressbook-query xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:prop><CR:address-data/></D:prop><CR:filter><CR:prop-filter name="EMAIL"><CR:text-match match-type="equals">mullayam06@outlook.com</CR:text-match></CR:prop-filter></CR:filter></CR:addressbook-query>`, map[string]string{"Depth": "1"})
	check("a new address book starts with the default contact (Mulayam Singh, Software Engineer, Enjoys)", code == 207 && strings.Contains(body, "FN:Mulayam Singh") && strings.Contains(body, "https://enjoys.in") && strings.Contains(body, "+91 93063 73743") && strings.Contains(body, "TITLE:Software Engineer"), code, " ", trim(body))
	syncToken := ""
	if len(tm) == 2 {
		syncToken = tm[1]
	}

	card := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:urn:uuid:e2e-grace\r\nFN:Grace Hopper\r\nN:Hopper;Grace;;;\r\n" +
		"EMAIL;TYPE=work:grace@navy.e2e.test\r\nTEL;TYPE=cell:+1 555 0100\r\nX-E2E-KEEP:kept\r\nEND:VCARD\r\n"
	cardPath := bookHref + "grace.vcf"
	code, hdr, body = dav("PUT", cardPath, card, map[string]string{"Content-Type": "text/vcard; charset=utf-8", "If-None-Match": "*"})
	etag := ""
	if hdr != nil {
		etag = hdr.Get("ETag")
	}
	check("CardDAV PUT creates a contact with an ETag", code == 201 && etag != "", code, " ", trim(body))
	code, hdr, body = dav("GET", cardPath, "", nil)
	check("GET returns the vCard byte for byte", code == 200 && body == card && hdr != nil && strings.HasPrefix(hdr.Get("Content-Type"), "text/vcard"), code)
	code, _, _ = dav("PUT", cardPath, card, map[string]string{"Content-Type": "text/vcard", "If-None-Match": "*"})
	check("PUT with If-None-Match: * on an existing contact → 412", code == 412, code)
	code, _, body = dav("PUT", bookHref+"dup.vcf", card, map[string]string{"Content-Type": "text/vcard"})
	check("the same UID under another name → 409 no-uid-conflict", code == 409 && strings.Contains(body, "no-uid-conflict"), code, " ", trim(body))
	code, _, body = dav("REPORT", bookHref, `<?xml version="1.0"?><D:sync-collection xmlns:D="DAV:"><D:sync-token>`+syncToken+`</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/></D:prop></D:sync-collection>`, nil)
	check("sync-collection from the old token lists the new contact", code == 207 && strings.Contains(body, "grace.vcf"), code, " ", trim(body))
	code, _, body = dav("REPORT", bookHref, `<?xml version="1.0"?><CR:addressbook-query xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/></D:prop><CR:filter><CR:prop-filter name="EMAIL"><CR:text-match match-type="contains">navy.e2e</CR:text-match></CR:prop-filter></CR:filter></CR:addressbook-query>`, map[string]string{"Depth": "1"})
	check("addressbook-query by email finds it", code == 207 && strings.Contains(body, "grace.vcf"), code, " ", trim(body))

	jmapCall := func(c client, method string, args map[string]any) map[string]any {
		args["accountId"] = tenant + ":" + tenant // the session's accountId
		code, b := c.do("POST", "/jmap/api", map[string]any{
			"using":       []string{"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:contacts"},
			"methodCalls": []any{[]any{method, args, "c1"}},
		}, nil)
		var r struct{ MethodResponses [][]json.RawMessage }
		_ = json.Unmarshal(b, &r)
		if code != 200 || len(r.MethodResponses) == 0 || len(r.MethodResponses[0]) < 2 {
			return map[string]any{"_error": fmt.Sprint(code, " ", string(b))}
		}
		var name string
		_ = json.Unmarshal(r.MethodResponses[0][0], &name)
		out := map[string]any{}
		_ = json.Unmarshal(r.MethodResponses[0][1], &out)
		if name == "error" {
			out["_error"] = string(r.MethodResponses[0][1])
		}
		return out
	}
	code, b = alice.do("GET", "/jmap/session", nil, nil)
	check("the JMAP session advertises urn:ietf:params:jmap:contacts", code == 200 && strings.Contains(string(b), "urn:ietf:params:jmap:contacts"), code)
	q := jmapCall(alice, "ContactCard/query", map[string]any{"filter": map[string]any{"email": "grace@navy"}})
	ids, _ := q["ids"].([]any)
	check("JMAP ContactCard/query finds the CardDAV contact", len(ids) == 1, q)
	cardID, _ := func() (string, bool) {
		if len(ids) == 1 {
			s, ok := ids[0].(string)
			return s, ok
		}
		return "", false
	}()
	g := jmapCall(alice, "ContactCard/get", map[string]any{"ids": []string{cardID}})
	gl, _ := g["list"].([]any)
	gotName := ""
	if len(gl) == 1 {
		if n, ok := gl[0].(map[string]any)["name"].(map[string]any); ok {
			gotName, _ = n["full"].(string)
		}
	}
	check("ContactCard/get shows it as JSContact", gotName == "Grace Hopper", g)
	sres := jmapCall(alice, "ContactCard/set", map[string]any{"update": map[string]any{cardID: map[string]any{
		"emails/e1/address": "grace@yale.e2e.test",
	}}})
	updMap, _ := sres["updated"].(map[string]any)
	_, updated := updMap[cardID]
	check("ContactCard/set patches an email", updated, sres)
	code, hdr, body = dav("GET", cardPath, "", nil)
	check("CardDAV sees the JMAP change, other properties kept", code == 200 && strings.Contains(body, "grace@yale.e2e.test") && strings.Contains(body, "X-E2E-KEEP:kept") && hdr.Get("ETag") != etag, code, " ", trim(body))
	if hdr != nil {
		etag = hdr.Get("ETag")
	}

	mcpTool := func(c client, name string, args map[string]any) (int, string) {
		code, b := c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args}},
			map[string]string{"Accept": "application/json, text/event-stream"})
		return code, string(b)
	}
	code, body = mcpTool(alice, "search_contacts", map[string]any{"query": "grace"})
	check("MCP search_contacts finds her new email", code == 200 && strings.Contains(body, "grace@yale.e2e.test") && !strings.Contains(body, `"isError":true`), code, " ", trim(body))
	code, body = mcpTool(alice, "create_contact", map[string]any{"name": "Alan Turing", "emails": []any{map[string]any{"address": "alan@e2e.test", "type": "work"}}})
	check("MCP create_contact adds a contact", code == 200 && strings.Contains(body, "alan@e2e.test") && !strings.Contains(body, `"isError":true`), code, " ", trim(body))
	code, _, body = dav("PROPFIND", bookHref, `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:getetag/></D:prop></D:propfind>`, map[string]string{"Depth": "1"})
	check("CardDAV lists the contact made over MCP (with the default contact and Grace)", code == 207 && strings.Count(body, ".vcf") == 3, code, " ", trim(body))

	beforeDel, _ := jmapCall(alice, "ContactCard/get", map[string]any{"ids": []string{}})["state"].(string)
	code, _, _ = dav("DELETE", cardPath, "", map[string]string{"If-Match": `"stale"`})
	check("DELETE with a stale If-Match → 412", code == 412, code)
	code, _, _ = dav("DELETE", cardPath, "", map[string]string{"If-Match": etag})
	check("DELETE with the current ETag", code == 204, code)
	code, _, body = dav("REPORT", bookHref, `<?xml version="1.0"?><D:sync-collection xmlns:D="DAV:"><D:sync-token>`+syncToken+`</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/></D:prop></D:sync-collection>`, nil)
	check("sync-collection reports the deleted contact as 404", code == 207 && strings.Contains(body, "grace.vcf") && strings.Contains(body, "404"), code, " ", trim(body))
	ch := jmapCall(alice, "ContactCard/changes", map[string]any{"sinceState": beforeDel})
	destroyed, _ := ch["destroyed"].([]any)
	check("ContactCard/changes reports it destroyed", len(destroyed) == 1 && destroyed[0] == cardID, ch)

	// Someone else's address books stay closed.
	carolDAV := func(method, path string) int {
		req, _ := http.NewRequest(method, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+carol.token)
		req.Header.Set("Depth", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	check("carol cannot list alice's address books", carolDAV("PROPFIND", home) == 403)
	cq := jmapCall(carol, "ContactCard/query", map[string]any{})
	check("carol's JMAP account cannot be pointed at alice's", cq["_error"] != nil && strings.Contains(fmt.Sprint(cq["_error"]), "accountNotFound"), cq)

	// ---- 11. a server with no way to send ----
	fmt.Println("== 11. restart without server SMTP: nothing configured")
	stopServer()
	startServer(false, sinkServer)
	_, st = alice.delivery(calID)
	av = available(st)
	check("auto has no route, with a reason", st.Mode == "auto" && st.Route == "" && st.Reason != "", st.Route, " ", st.Reason)
	check("only auto offered as available", av["auto"] && !av["smtp"] && !av["relay"] && !av["system"], av)
	code, _, raw = alice.setDelivery(calID, "system")
	check("system refused without SMTP_HOST → 409", code == 409, code, " ", raw)
	jc = jmapCal()
	check("JMAP canSendInvitations false", jc["canSendInvitations"] == false, jc["canSendInvitations"], " ", jc["_error"])
	before := sinkServer.count() + sinkCal.count()
	uid, code, _ = alice.putEvent(tenant, calID, "nowhere", "guest6@outside.test")
	check("CalDAV PUT still works", code == 201 || code == 204, code)
	s, e = messageStatus(uid, "guest6@outside.test", 15*time.Second)
	check("message marked unconfigured_smtp with the reason", s == "unconfigured_smtp" && strings.Contains(e, "No way to send"), s, " ", e)
	time.Sleep(time.Second)
	check("no email sent anywhere", sinkServer.count()+sinkCal.count() == before)

	// ---- 12. the database ----
	fmt.Println("== 12. database")
	var migrated bool
	_ = appDB.QueryRow(`SELECT EXISTS (SELECT 1 FROM caldev.schema_migrations WHERE filename LIKE '%013_calendar_mail_delivery.sql')`).Scan(&migrated)
	check("migration 013 recorded", migrated)
	_, err = appDB.Exec(`UPDATE caldev.calendars SET mail_delivery = 'pigeon' WHERE id = $1`, calID)
	check("database refuses an unknown mail_delivery", err != nil, err)

	stopServer()
	var panics int
	if lb, err := os.ReadFile(work + "/server.log"); err == nil {
		panics = strings.Count(string(lb), "panic")
	}
	check("no panics in the server log", panics == 0, panics)

	fmt.Printf("\n== %d passed, %d failed\n", passed, failed)
	for _, f := range failures {
		fmt.Println("  - " + f)
	}
	cleanup()
	if failed > 0 {
		fmt.Printf("server log: %s/server.log\n", work)
		os.Exit(1)
	}
	if workIsTemp {
		_ = os.RemoveAll(work)
	}
}

// decodeMIME returns the decoded text of every part of a MIME message (quoted-printable and base64
// undone), so checks do not depend on line folding.
func decodeMIME(raw string) string {
	msg, err := netmail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	var out strings.Builder
	var walk func(h textproto.MIMEHeader, body io.Reader)
	walk = func(h textproto.MIMEHeader, body io.Reader) {
		mt, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
		if strings.HasPrefix(mt, "multipart/") {
			mr := multipart.NewReader(body, params["boundary"])
			for {
				p, err := mr.NextRawPart()
				if err != nil {
					return
				}
				walk(p.Header, p)
			}
		}
		switch strings.ToLower(h.Get("Content-Transfer-Encoding")) {
		case "quoted-printable":
			body = quotedprintable.NewReader(body)
		case "base64":
			body = base64.NewDecoder(base64.StdEncoding, body)
		}
		b, _ := io.ReadAll(body)
		out.Write(b)
		out.WriteString("\n")
	}
	walk(textproto.MIMEHeader(msg.Header), msg.Body)
	return out.String()
}

func trim(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
