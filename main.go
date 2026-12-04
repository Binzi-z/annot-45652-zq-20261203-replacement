package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	srv := NewServer(NewStore())
	log.Printf("盘点扫描复查服务监听 http://%s （件号上限 %d）", addr, MaxItem)
	if err := http.ListenAndServe(addr, srv); err != nil {
		log.Fatal(err)
	}
}
