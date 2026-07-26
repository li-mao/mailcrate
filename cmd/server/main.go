package main

import (
	"log"

	"github.com/limao/mailsendbox/internal/config"
)

func main() {
	if _, err := config.Load(); err != nil {
		log.Fatal(err)
	}
}
