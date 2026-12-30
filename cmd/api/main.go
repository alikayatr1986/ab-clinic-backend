package main

import (
	"log"
	"medcation.care/backend/internal/bootstrap"
)

func main() {
	if err := bootstrap.Run("api"); err != nil {
		log.Fatal(err)
	}
}
