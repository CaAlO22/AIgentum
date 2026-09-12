// ag-remote 是 AIgentum 的远程接入服务（独立可执行文件，需用户手动启动）：
// 在本机启动一个极简 SSH 服务端，远端用户通过任意 ssh 客户端连接后
// 即可获得与 ag-cui 一致的交互式会话——思考窗口、流式 Markdown、
// 工具审批等全部可用。
//
// 用法：
//
//	ag-remote                          # 监听 127.0.0.1:2222（仅本机）
//	ag-remote -listen 0.0.0.0:2222     # 显式暴露到所有网卡（有风险，见下）
//	ssh -p 2222 localhost              # 配合端口转发/内网穿透/隧道使用
//
// 默认只监听回环地址：连入者获得的是一个带完整 shell 工具的 agent 会话，
// 不应无意间暴露到局域网或公网。需要远端直连时请显式指定监听地址，
// 并优先使用 SSH 隧道 / 内网穿透，而不是把端口开在网卡上。
//
// 配置来自用户级 ~/.config/aigentum/config.json 的 remote 节：
//
//	{ "remote": {
//	    "listen": "127.0.0.1:2222",
//	    "password": "${REMOTE_PASSWORD}",
//	    "hostkey": "（缺省 ~/.config/aigentum/ssh_host_ed25519_key）",
//	    "authorized_keys": "（缺省 ~/.config/aigentum/authorized_keys）"
//	} }
//
// password 与 authorized_keys 至少配置其一，否则拒绝启动。
// 主机密钥缺失时自动生成，客户端 known_hosts 指纹保持稳定。
// 远端会话的工作目录为 ag-remote 的启动目录（项目根）。
package main

import (
	"crypto/ed25519"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"

	"aigentum/internal/config"
	"aigentum/internal/cui"
	"aigentum/internal/ipc"
	"aigentum/internal/sshserver"
)

// defaultListenAddr 默认监听地址：仅回环。
// 连入者拿到的是一个带 shell 工具的 agent 会话，默认不应暴露到网络。
const defaultListenAddr = "127.0.0.1:2222"

func main() {
	listen := flag.String("listen", "", "listen address (overrides remote.listen, default \""+defaultListenAddr+"\")")
	flag.Parse()

	cfg, err := loadRemoteConfig()
	if err != nil {
		fatal(err)
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if cfg.Listen == "" {
		cfg.Listen = defaultListenAddr
	}

	confDir, err := configDir()
	if err != nil {
		fatal(err)
	}
	if cfg.HostKey == "" {
		cfg.HostKey = filepath.Join(confDir, "ssh_host_ed25519_key")
	}
	if cfg.AuthorizedKeys == "" {
		cfg.AuthorizedKeys = filepath.Join(confDir, "authorized_keys")
	}

	hostKey, created, err := sshserver.LoadOrCreateHostKey(cfg.HostKey)
	if err != nil {
		fatal(err)
	}
	keys, err := sshserver.LoadAuthorizedKeys(cfg.AuthorizedKeys)
	if err != nil {
		fatal(fmt.Errorf("load authorized_keys: %w", err))
	}

	if cfg.Password == "" && len(keys) == 0 {
		fatal(fmt.Errorf("no authentication configured\n"+
			"  set remote.password or remote.authorized_keys in the user config:\n"+
			"    %s\n"+
			"  (password supports ${ENV_VAR} expansion; authorized_keys accepts ssh-ed25519 lines)",
			userConfigDisplay()))
	}

	corePath, err := ipc.FindCoreBinary()
	if err != nil {
		fatal(err)
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		fatal(fmt.Errorf("listen on %s: %w", cfg.Listen, err))
	}

	printBanner(ln, cfg, hostKey, created, keys, corePath)

	// Ctrl+C：关闭监听器退出（进行中的远端会话随进程结束被断开）。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		<-sigCh
		fmt.Println("\nag-remote: shutting down...")
		ln.Close()
	}()

	sshCfg := &sshserver.Config{
		Password:       cfg.Password,
		HostKey:        hostKey,
		AuthorizedKeys: keys,
		Handler:        func(ch *sshserver.Channel) { runSession(ch, corePath) },
		Log:            log.New(os.Stderr, "[ag-remote] ", log.LstdFlags),
	}
	if err := sshserver.Serve(ln, sshCfg); err != nil {
		fmt.Fprintln(os.Stderr, "ag-remote:", err)
	}
	fmt.Println("ag-remote: stopped")
}

// loadRemoteConfig 加载用户级配置的 remote 节；配置文件不存在时返回零值。
func loadRemoteConfig() (config.Remote, error) {
	path, err := config.UserConfigPath()
	if err != nil {
		return config.Remote{}, err
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return config.Remote{}, nil
	}
	c, err := config.LoadFile(path)
	if err != nil {
		return config.Remote{}, err
	}
	return c.Remote, nil
}

func configDir() (string, error) {
	path, err := config.UserConfigPath()
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

func userConfigDisplay() string {
	if path, err := config.UserConfigPath(); err == nil {
		return path
	}
	return "~/.config/aigentum/config.json"
}

// printBanner 打印启动信息：监听地址、认证方式、主机密钥指纹、
// 局域网接入示例。指纹供用户在客户端首次连接时核对。
func printBanner(ln net.Listener, cfg config.Remote, hostKey ed25519.PrivateKey, created bool, keys []ed25519.PublicKey, corePath string) {
	auth := "password"
	switch {
	case cfg.Password == "":
		auth = "publickey"
	case len(keys) > 0:
		auth = "password + publickey"
	}
	fp := sshserver.Fingerprint(hostKey.Public().(ed25519.PublicKey))

	fmt.Printf("%sag-remote%s  AIgentum SSH service\n", cui.Bold, cui.Reset)
	fmt.Printf("  listen:     %s\n", ln.Addr().String())
	if !isLoopbackAddr(cfg.Listen) {
		fmt.Printf("%s  WARNING: listening on a non-loopback address — every interface on this\n"+
			"  machine can reach this service, and sessions expose the full shell tool.\n"+
			"  Prefer an SSH tunnel / VPN, or listen on %s.%s\n",
			cui.Yellow, defaultListenAddr, cui.Reset)
	}
	fmt.Printf("  auth:       %s (%d authorized key(s))\n", auth, len(keys))
	fmt.Printf("  host key:   %s%s\n", fp, map[bool]string{true: " (generated)", false: ""}[created])
	if port := listenPort(ln); port != 0 {
		for _, ip := range lanAddrs() {
			fmt.Printf("  lan access: ssh -p %d %s\n", port, ip)
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		fmt.Printf("  session dir: %s\n", cwd)
	}
	fmt.Printf("  core:       %s\n", corePath)
	fmt.Println("  press Ctrl+C to stop (remote sessions will be disconnected)")
}

// isLoopbackAddr 判断监听地址是否只绑定本机（回环）。
// 空 host（":2222"）、0.0.0.0、:: 都会监听所有网卡，视为非回环。
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	switch host {
	case "", "0.0.0.0", "::":
		return false
	case "localhost":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// listenPort 从监听器地址提取端口。
func listenPort(ln net.Listener) int {
	if addr, ok := ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// lanAddrs 列出本机非回环 IPv4 地址。
func lanAddrs() []string {
	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && ipn.IP.To4() != nil {
			out = append(out, ipn.IP.String())
		}
	}
	return out
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "ag-remote: %v\n", err)
	os.Exit(1)
}
