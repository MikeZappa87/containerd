//go:build linux

/*
   Copyright The containerd Authors.

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"

	networkservice "github.com/containernetworking/cni/networkservice/v2"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	socket := flag.String("socket", "", "absolute path to the network service Unix socket")
	flag.Parse()
	if !filepath.IsAbs(*socket) {
		return errors.New("socket must be an absolute path")
	}

	oldMask := unix.Umask(0077)
	listener, err := net.Listen("unix", *socket)
	unix.Umask(oldMask)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", *socket, err)
	}
	defer listener.Close()
	if err := os.Chmod(*socket, 0600); err != nil {
		return fmt.Errorf("restrict socket permissions: %w", err)
	}

	server := grpc.NewServer()
	networkservice.RegisterNetworkServiceServer(server, &networkServer{})
	log.Printf("serving experimental network service on %s", *socket)
	return server.Serve(listener)
}
