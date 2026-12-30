package main

import (
	"log"
	"net/http"
	"net/url"
	"time"
)

const upstreamBaseURL = "https://agent.zufe.edu.cn:30943/api"

func main() {
	cfg, err := loadConfig("config.json")
	if err != nil {
		log.Fatal(err)
	}

	base, err := url.Parse(upstreamBaseURL)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{
		Addr:              cfg.listenAddr(),
		Handler:           newGateway(base, newChatTransformer),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	log.Printf("网关启动 http://%s/v1 -> %s", server.Addr, base)
	log.Fatal(server.ListenAndServe())
}
