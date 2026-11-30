package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/itsyamin/flitnix/internal/remote"
	"github.com/pion/turn/v4"
)

func main() {
	var (
		listenAddr   = flag.String("listen", ":8443", "HTTP/WebSocket signaling listen address")
		tlsCert      = flag.String("tls-cert", "", "Optional TLS certificate PEM path")
		tlsKey       = flag.String("tls-key", "", "Optional TLS private key PEM path")
		authToken    = flag.String("auth-token", os.Getenv("FLITNIX_RELAY_TOKEN"), "Optional Bearer token required to join signaling rooms")
		maxRooms     = flag.Int("max-rooms", 512, "Maximum concurrent signaling rooms")
		maxPeers     = flag.Int("max-peers", 8, "Maximum peers per room")
		trustProxy   = flag.Bool("trust-proxy-headers", false, "Key rate limits on X-Forwarded-For (only behind a trusted reverse proxy)")
		turnListen   = flag.String("turn-listen", "", "Optional UDP STUN/TURN listen address (e.g. 0.0.0.0:3478)")
		turnPublicIP = flag.String("turn-public-ip", "", "Public IP advertised by optional TURN relay")
		turnRealm    = flag.String("turn-realm", "flitnix", "TURN authentication realm")
		turnUser     = flag.String("turn-user", os.Getenv("FLITNIX_TURN_USER"), "TURN username (required if -turn-listen is set)")
		turnPass     = flag.String("turn-pass", os.Getenv("FLITNIX_TURN_PASS"), "TURN password (required if -turn-listen is set)")
	)
	flag.Parse()

	relay := remote.NewRelayServer(remote.RelayConfig{
		AuthToken:         *authToken,
		TrustProxyHeaders: *trustProxy,
		MaxRooms:          *maxRooms,
		MaxPeersPerRoom:   *maxPeers,
	})

	srv := &http.Server{
		Addr:              *listenAddr,
		Handler:           relay.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	var turnSrv *turn.Server
	if *turnListen != "" {
		if *turnPublicIP == "" || *turnUser == "" || *turnPass == "" {
			log.Fatal("flitnix-relay: -turn-public-ip, -turn-user, and -turn-pass are required when -turn-listen is enabled")
		}
		udpConn, err := net.ListenPacket("udp4", *turnListen)
		if err != nil {
			log.Fatalf("flitnix-relay: TURN UDP listen failed: %v", err)
		}
		pubIP := net.ParseIP(*turnPublicIP)
		if pubIP == nil {
			log.Fatalf("flitnix-relay: invalid -turn-public-ip %q", *turnPublicIP)
		}
		authMap := map[string][]byte{
			*turnUser: turn.GenerateAuthKey(*turnUser, *turnRealm, *turnPass),
		}
		turnSrv, err = turn.NewServer(turn.ServerConfig{
			Realm: *turnRealm,
			AuthHandler: func(username, realm string, srcAddr net.Addr) ([]byte, bool) {
				if realm != *turnRealm {
					return nil, false
				}
				key, ok := authMap[username]
				return key, ok
			},
			PacketConnConfigs: []turn.PacketConnConfig{
				{
					PacketConn: udpConn,
					RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
						RelayAddress: pubIP,
						Address:      "0.0.0.0",
					},
				},
			},
		})
		if err != nil {
			log.Fatalf("flitnix-relay: TURN server init failed: %v", err)
		}
		log.Printf("flitnix-relay: STUN/TURN UDP listening on %s (public IP %s, zero file storage)", *turnListen, pubIP.String())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if turnSrv != nil {
			_ = turnSrv.Close()
		}
	}()

	log.Printf("flitnix-relay: signaling listening on %s (storesFiles=false)", *listenAddr)
	var err error
	if *tlsCert != "" && *tlsKey != "" {
		err = srv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = srv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "flitnix-relay error: %v\n", err)
		os.Exit(1)
	}
}
