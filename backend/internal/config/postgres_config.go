package config

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EffectivePostgresConfig adalah representasi tunggal yang dipakai untuk
// validasi dan koneksi. PoolConfig dan ConnConfig menunjuk ke konfigurasi pgx
// yang sama; jangan membuat koneksi dari string mentah yang berbeda.
type EffectivePostgresConfig struct {
	PoolConfig *pgxpool.Config
	ConnConfig *pgx.ConnConfig

	rawQuery       url.Values
	rawPasswordSet bool
}

// PostgresEndpoint adalah satu primary/fallback efektif dari pgx.
type PostgresEndpoint struct {
	Host      string
	Port      uint16
	Network   string
	TLSConfig *tls.Config
}

// Endpoints mengembalikan primary diikuti seluruh fallback dalam urutan pgx.
func (c *EffectivePostgresConfig) Endpoints() []PostgresEndpoint {
	if c == nil || c.ConnConfig == nil {
		return nil
	}
	cfg := c.ConnConfig
	endpoints := make([]PostgresEndpoint, 0, 1+len(cfg.Fallbacks))
	appendEndpoint := func(host string, port uint16, tlsConfig *tls.Config) {
		network, _ := pgconn.NetworkAddress(host, port)
		endpoints = append(endpoints, PostgresEndpoint{Host: host, Port: port, Network: network, TLSConfig: tlsConfig})
	}
	appendEndpoint(cfg.Host, cfg.Port, cfg.TLSConfig)
	for _, fallback := range cfg.Fallbacks {
		appendEndpoint(fallback.Host, fallback.Port, fallback.TLSConfig)
	}
	return endpoints
}

func (c *EffectivePostgresConfig) rawQueryValues() url.Values {
	if c == nil {
		return nil
	}
	out := url.Values{}
	for key, values := range c.rawQuery {
		out[key] = append([]string(nil), values...)
	}
	return out
}

var allowedPostgresQueryKeys = map[string]bool{
	"sslmode":          true,
	"sslrootcert":      true,
	"application_name": true,
	"connect_timeout":  true,
	"timezone":         true,

	"statement_cache_capacity":   true,
	"description_cache_capacity": true,
	"default_query_exec_mode":    true,

	"pool_max_conns":                true,
	"pool_min_conns":                true,
	"pool_min_idle_conns":           true,
	"pool_max_conn_lifetime":        true,
	"pool_max_conn_idle_time":       true,
	"pool_health_check_period":      true,
	"pool_max_conn_lifetime_jitter": true,
	"pool_ping_timeout":             true,
}

var forbiddenPostgresQueryKeys = map[string]bool{
	"host": true, "port": true, "user": true, "password": true,
	"dbname": true, "database": true, "service": true, "servicefile": true,
	"passfile": true, "options": true, "search_path": true,
	"target_session_attrs": true, "row_security": true,
	"sslcert": true, "sslkey": true, "sslpassword": true, "sslcertmode": true,
	"sslnegotiation": true, "sslsni": true, "channel_binding": true,
	"require_auth": true, "min_protocol_version": true, "max_protocol_version": true,
}

// parsePostgresQuery menolak duplicate, encoded/case-variant key, alias ssl,
// identity override, dan parameter yang tidak dapat diaudit secara efektif.
func parsePostgresQuery(rawQuery string) (url.Values, error) {
	out := url.Values{}
	if rawQuery == "" {
		return out, nil
	}
	seen := map[string]bool{}
	// Decoder URI pgx/libpq mempertahankan '+' literal, sedangkan
	// url.QueryUnescape menafsirkannya sebagai spasi. Tolak raw '+' dan gunakan
	// PathUnescape agar '%20' (spasi) serta '%2B' (plus) mempunyai arti yang
	// sama pada validasi FlowCBT dan konfigurasi efektif pgx.
	if strings.Contains(rawQuery, "+") {
		return nil, errors.New("raw '+' pada query tidak diizinkan karena ambigu; gunakan %20 untuk spasi dan %2B untuk plus literal")
	}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			return nil, errors.New("query mempunyai komponen kosong")
		}
		rawKey, rawValue, found := strings.Cut(part, "=")
		if !found || strings.Contains(rawValue, "=") {
			return nil, fmt.Errorf("query component %q harus mempunyai tepat satu '='; encode '=' sebagai %%3D", part)
		}
		key, err := url.PathUnescape(rawKey)
		if err != nil {
			return nil, fmt.Errorf("query key malformed: %w", err)
		}
		value, err := url.PathUnescape(rawValue)
		if err != nil {
			return nil, fmt.Errorf("query value untuk %q malformed: %w", key, err)
		}
		if key == "" || rawKey != key || key != strings.ToLower(key) {
			return nil, fmt.Errorf("query key %q mempunyai varian case/ambigu atau encoding; gunakan lowercase tanpa encoded key", rawKey)
		}
		if !utf8.ValidString(key) || !utf8.ValidString(value) || strings.ContainsRune(key, '\x00') || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("query mengandung encoding/NUL tidak valid")
		}
		for _, r := range value {
			if unicode.IsControl(r) {
				return nil, fmt.Errorf("query value untuk %q mengandung control character", key)
			}
		}
		canonicalKey := key
		if canonicalKey == "dbname" {
			canonicalKey = "database"
		}
		if canonicalKey == "ssl" {
			canonicalKey = "sslmode"
		}
		if seen[canonicalKey] {
			return nil, fmt.Errorf("query key %q harus muncul tepat satu kali; duplikasi/ambigu ditolak", key)
		}
		seen[canonicalKey] = true
		if key == "ssl" {
			return nil, errors.New("alias query ssl tidak diizinkan; gunakan tepat satu sslmode eksplisit")
		}
		if forbiddenPostgresQueryKeys[key] {
			return nil, fmt.Errorf("query key %q dapat mengoverride identitas/TLS/search_path/fallback dan tidak diizinkan", key)
		}
		if !allowedPostgresQueryKeys[key] {
			return nil, fmt.Errorf("query key %q tidak berada pada allowlist konfigurasi efektif", key)
		}
		out.Add(key, value)
	}
	return out, nil
}

var allowedEffectiveRuntimeParams = map[string]bool{
	"application_name": true,
	"timezone":         true,
}

type rawPostgresURL struct {
	username    string
	password    string
	passwordSet bool
	host        string
	port        uint16
	database    string
	rawQuery    string
}

// parseRawPostgresHostPort mem-pin satu endpoint mentah. Port wajib berupa
// angka eksplisit agar PGPORT/service/default socket tidak pernah mengisi
// bagian yang kosong. IPv6 harus memakai bracket; comma (termasuk hasil decode)
// ditolak karena pgx menafsirkannya sebagai multi-host/fallback.
func parseRawPostgresHostPort(raw string) (string, uint16, error) {
	var host string
	var port uint16
	if raw == "" || strings.Contains(raw, ",") {
		return host, port, errors.New("tepat satu host non-empty tanpa multi-host/fallback/empty element wajib diisi")
	}
	var hostRaw, portRaw string
	bracketed := strings.HasPrefix(raw, "[")
	if bracketed {
		end := strings.Index(raw, "]")
		if end <= 1 {
			return host, port, errors.New("IPv6 bracket host kosong/malformed")
		}
		hostRaw = raw[1:end]
		remainder := raw[end+1:]
		if !strings.HasPrefix(remainder, ":") || len(remainder) == 1 || strings.Contains(remainder[1:], ":") {
			return host, port, errors.New("IPv6 host wajib diikuti tepat satu port eksplisit")
		}
		portRaw = remainder[1:]
	} else {
		if strings.Count(raw, ":") != 1 {
			return host, port, errors.New("host dan port numerik eksplisit wajib diisi; IPv6 harus memakai bracket")
		}
		hostRaw, portRaw, _ = strings.Cut(raw, ":")
	}
	if hostRaw == "" || portRaw == "" {
		return host, port, errors.New("host dan port tidak boleh kosong; ambient PGHOST/PGPORT tidak digunakan")
	}
	for _, r := range portRaw {
		if r < '0' || r > '9' {
			return host, port, errors.New("port harus numerik eksplisit; service name/encoded port tidak diizinkan")
		}
	}
	parsedPort, err := strconv.ParseUint(portRaw, 10, 16)
	if err != nil || parsedPort == 0 {
		return host, port, errors.New("port harus berada pada rentang 1..65535")
	}
	host, err = url.PathUnescape(hostRaw)
	if err != nil || host == "" || !utf8.ValidString(host) || strings.ContainsRune(host, '\x00') {
		return "", 0, errors.New("host kosong/malformed")
	}
	if host != strings.TrimSpace(host) || strings.Contains(host, ",") || strings.Contains(host, "@") || strings.ContainsAny(host, "[]") {
		return "", 0, errors.New("host mempunyai whitespace/comma/@/bracket ambigu; tepat satu endpoint wajib diisi")
	}
	if !bracketed && strings.Contains(host, ":") {
		return "", 0, errors.New("IPv6 literal/encoded colon harus memakai bracket pada authority")
	}
	for _, r := range host {
		if unicode.IsControl(r) {
			return "", 0, errors.New("host mengandung control character")
		}
	}
	if strings.Contains(host, "/") && !strings.HasPrefix(host, "/") {
		return "", 0, errors.New("Unix socket harus berupa absolute path; host TCP tidak boleh memuat '/'")
	}
	return host, uint16(parsedPort), nil
}

// parseRawPostgresURL memisahkan authority/path dengan batas yang sama seperti
// pgx, lalu mendekode komponen untuk dibandingkan dengan hasil efektif pgx.
// net/url tidak dipakai untuk authority karena menolak encoded Unix socket.
func parseRawPostgresURL(raw string) (rawPostgresURL, error) {
	var out rawPostgresURL
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd <= 0 {
		return out, errors.New("DSN harus berupa URL absolut postgres:// atau postgresql://")
	}
	scheme := raw[:schemeEnd]
	if scheme != "postgres" && scheme != "postgresql" {
		return out, errors.New("scheme harus postgres:// atau postgresql:// lowercase")
	}
	if strings.Contains(raw, "#") {
		return out, errors.New("fragment tidak diizinkan")
	}
	remainder := raw[schemeEnd+3:]
	pathStart := strings.Index(remainder, "/")
	if pathStart <= 0 {
		return out, errors.New("authority host dan path database wajib diisi")
	}
	authority := remainder[:pathStart]
	pathAndQuery := remainder[pathStart:]
	if strings.Count(authority, "@") != 1 {
		return out, errors.New("tepat satu userinfo/host separator '@' wajib diisi; encode '@' dalam credential")
	}
	at := strings.Index(authority, "@")
	if at <= 0 || at == len(authority)-1 {
		return out, errors.New("userinfo dan host pada authority wajib diisi")
	}
	userinfo := authority[:at]
	usernameRaw, passwordRaw, passwordSet := strings.Cut(userinfo, ":")
	username, err := url.PathUnescape(usernameRaw)
	if err != nil || strings.TrimSpace(username) == "" || !utf8.ValidString(username) || strings.ContainsRune(username, '\x00') {
		return out, errors.New("username pada authority kosong/malformed")
	}
	password := ""
	if passwordSet {
		password, err = url.PathUnescape(passwordRaw)
		if err != nil || !utf8.ValidString(password) || strings.ContainsRune(password, '\x00') {
			return out, errors.New("password pada authority malformed")
		}
	}
	host, port, err := parseRawPostgresHostPort(authority[at+1:])
	if err != nil {
		return out, err
	}
	pathRaw, rawQuery, _ := strings.Cut(pathAndQuery, "?")
	databaseRaw := strings.TrimPrefix(pathRaw, "/")
	database, err := url.PathUnescape(databaseRaw)
	if err != nil || database == "" || strings.Contains(database, "/") || !utf8.ValidString(database) || strings.ContainsRune(database, '\x00') {
		return out, errors.New("nama database pada path kosong/tidak valid")
	}
	out = rawPostgresURL{
		username: username, password: password, passwordSet: passwordSet,
		host: host, port: port, database: database, rawQuery: rawQuery,
	}
	return out, nil
}

// ParseEffectivePostgresConfig memparse URL melalui pgxpool/pgx dan
// memvalidasi hasil efektifnya. Password boleh berasal dari environment hanya
// untuk pemanggil koneksi non-production; validateProductionDSN tetap mewajibkan
// password eksplisit pada URL.
func ParseEffectivePostgresConfig(raw string) (*EffectivePostgresConfig, error) {
	out := &EffectivePostgresConfig{}
	if raw == "" {
		return nil, errors.New("DSN kosong")
	}
	if !utf8.ValidString(raw) || raw != strings.TrimSpace(raw) || strings.ContainsAny(raw, " \t\r\n") {
		return nil, errors.New("DSN mengandung whitespace/encoding tidak valid; encode komponen URL")
	}
	rawURL, err := parseRawPostgresURL(raw)
	if err != nil {
		return nil, err
	}
	query, err := parsePostgresQuery(rawURL.rawQuery)
	if err != nil {
		return nil, err
	}
	// Default pgx "prefer" membuat fallback. Satu-satunya kompatibilitas yang
	// dipertahankan adalah literal loopback/Unix socket tanpa sslmode DAN tanpa
	// PGSSLMODE ambient: normalisasi dilakukan sebelum pgx parse menjadi disable.
	// localhost, host remote, dan seluruh ambient PGSSLMODE tetap wajib eksplisit.
	parseRaw := raw
	if _, present := query["sslmode"]; !present {
		if _, ambient := os.LookupEnv("PGSSLMODE"); ambient {
			return nil, errors.New("sslmode pada DSN wajib eksplisit ketika PGSSLMODE ambient diset; ambient tidak diwarisi")
		}
		network, _ := pgconn.NetworkAddress(rawURL.host, rawURL.port)
		if network != "unix" && !localPostgresEndpoint(rawURL.host) {
			return nil, errors.New("sslmode eksplisit wajib untuk host non-loopback; default/ambient/fallback tidak diizinkan")
		}
		separator := "&"
		if !strings.Contains(parseRaw, "?") {
			separator = "?"
		} else if strings.HasSuffix(parseRaw, "?") {
			separator = ""
		}
		parseRaw += separator + "sslmode=disable"
		query.Set("sslmode", "disable")
	}
	sslMode, err := singlePostgresTLSQueryValue(query, "sslmode")
	if err != nil {
		return nil, fmt.Errorf("sslmode eksplisit wajib untuk mencegah default/ambient/fallback: %w", err)
	}
	switch sslMode {
	case "disable", "require", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("sslmode %q tidak diizinkan; allow/prefer/default/fallback ditolak", sslMode)
	}
	var expectedRootCAs *x509.CertPool
	if _, present := query["sslrootcert"]; present {
		rootCert, err := singlePostgresTLSQueryValue(query, "sslrootcert")
		if err != nil {
			return nil, err
		}
		expectedRootCAs, err = loadSSLRootCAPool(rootCert, time.Now())
		if err != nil {
			return nil, fmt.Errorf("sslrootcert tidak dapat diverifikasi: %w", err)
		}
	}
	poolConfig, err := pgxpool.ParseConfig(parseRaw)
	if err != nil {
		return nil, fmt.Errorf("pgx tidak dapat memparse konfigurasi efektif: %w", err)
	}
	connConfig := poolConfig.ConnConfig
	if connConfig.User != rawURL.username || connConfig.Database != rawURL.database {
		return nil, errors.New("identitas user/database efektif pgx berbeda dari authority/path")
	}
	if rawURL.passwordSet && connConfig.Password != rawURL.password {
		return nil, errors.New("password efektif pgx berbeda dari userinfo authority")
	}
	// Pin raw authority terhadap endpoint yang benar-benar akan dipakai pgx.
	// Pemeriksaan ini terjadi setelah ParseConfig (tanpa network I/O) tetapi
	// sebelum pgxpool.NewWithConfig/pgx.Connect mana pun dapat melakukan dial.
	if connConfig.Host != rawURL.host || connConfig.Port != rawURL.port {
		return nil, fmt.Errorf("endpoint efektif pgx %q:%d berbeda dari raw host/port %q:%d; ambient/default tidak diizinkan",
			connConfig.Host, connConfig.Port, rawURL.host, rawURL.port)
	}
	if len(connConfig.Fallbacks) != 0 {
		return nil, errors.New("seluruh fallback/multi-host/sslmode allow/prefer ditolak karena identitas cluster per koneksi tidak dapat dibuktikan")
	}
	if expectedRootCAs != nil {
		// Bandingkan isi pool, bukan path: file yang divalidasi FlowCBT harus
		// sama dengan file yang benar-benar dimuat ke TLS config pgx.
		if connConfig.TLSConfig == nil || connConfig.TLSConfig.RootCAs == nil || !connConfig.TLSConfig.RootCAs.Equal(expectedRootCAs) {
			return nil, errors.New("sslrootcert efektif pgx berbeda dari root CA yang diverifikasi; path/encoding ambigu ditolak")
		}
	}
	for key := range connConfig.RuntimeParams {
		if key == "search_path" || key == "options" {
			return nil, fmt.Errorf("runtime parameter %q dapat mengubah search_path/row_security dan tidak diizinkan", key)
		}
		if !allowedEffectiveRuntimeParams[key] {
			return nil, fmt.Errorf("runtime parameter efektif %q tidak berada pada allowlist", key)
		}
	}
	if connConfig.ValidateConnect != nil || connConfig.RequireAuth != "" || connConfig.SSLNegotiation != "" {
		return nil, errors.New("target_session_attrs/require_auth/sslnegotiation ambient atau fallback tidak dapat diverifikasi")
	}
	if connConfig.ChannelBinding != "" && connConfig.ChannelBinding != "prefer" {
		return nil, fmt.Errorf("channel_binding efektif %q tidak diizinkan", connConfig.ChannelBinding)
	}
	if connConfig.MinProtocolVersion != "3.0" || connConfig.MaxProtocolVersion != "3.0" {
		return nil, errors.New("protocol version efektif harus default PostgreSQL 3.0")
	}
	// Kunci shadow relation $user/non-public dan query override. Seluruh user
	// schema tetap diaudit oleh guard ACL sebagai defense in depth.
	connConfig.RuntimeParams["search_path"] = "public"

	out.PoolConfig = poolConfig
	out.ConnConfig = connConfig
	out.rawQuery = query
	out.rawPasswordSet = rawURL.passwordSet
	return out, nil
}
