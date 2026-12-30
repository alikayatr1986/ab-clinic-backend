package main

import (
	"context"
	"fmt"
	"log"
	"medcation.care/backend/migrations"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	count, err := migrations.Up(ctx, os.Getenv("MEDCATION_MIGRATOR_URL"))
	if err != nil {
		log.Fatal("core migration failed")
	}
	fmt.Printf("applied %d migrations\n", count)
}
