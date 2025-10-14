package main

import (
	"flag"
	"fmt"
)

var (
	flagConfigPath = flag.String("config", "./config.yaml", "Path to config file")

	// set as flags as they are more convenient for debugging
	flagDebugAllRequests = flag.Bool("debug-all-requests", false, "capture and print all HTTP requests and responses")
	flagDebugTSNet       = flag.Bool("debug-tsnet", false, "enable tsnet.Server logging")
)

func main() {
	fmt.Println("it's gonna be cool")
}
