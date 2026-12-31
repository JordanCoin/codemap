package main

import (
	"log"
	"net/http"

	"example.com/orders/api"
	"example.com/orders/service"
	"example.com/orders/store"
)

func main() {
	orders := service.New(store.New(store.Order{ID: "a1", TotalCents: 1250}))
	log.Fatal(http.ListenAndServe("localhost:8080", api.New(orders)))
}
