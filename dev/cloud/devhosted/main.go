// Command devhosted is the helper behind `make dev HOSTED=1` when a local
// control plane is in play. It holds the parts of that loop that are too much
// for a Makefile recipe:
//
//	seed        write the dev seed from the connection file
//	plain-seed  take a control plane out of the seed when the connection file is gone
//	sync-state  make the brain's stored state follow the seed
//	check       print whether the box registered, and a free AI check
//
// It is a dev tool and takes no part in a box. It never relaxes anything the
// brain checks: the AI check signs with the brain's own key and goes through the
// brain's own inference client, and registering stays the brain's job.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "seed":
		err = runSeed(os.Args[2:])
	case "plain-seed":
		err = runPlainSeed(os.Args[2:])
	case "sync-state":
		err = runSyncState(os.Args[2:])
	case "check":
		err = runCheck(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: devhosted seed|plain-seed|sync-state|check [flags]")
	os.Exit(2)
}

func runSeed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	var (
		box  = fs.String("box", "", "the dev box id")
		key  = fs.String("verification-key", "", "the portal's public key, base64")
		conn = fs.String("connection", "", "the connection file")
		out  = fs.String("out", "", "the seed file to write")
	)
	_ = fs.Parse(args)
	if *box == "" || *key == "" || *conn == "" || *out == "" {
		return fmt.Errorf("seed needs -box, -verification-key, -connection and -out")
	}
	c, err := readConnection(*conn, *box)
	if err != nil {
		return err
	}
	changed, err := writeSeed(*out, buildSeed(*box, *key, c))
	if err != nil {
		return err
	}
	if changed {
		fmt.Printf("hosted dev box %s: seed written to %s from %s\n", *box, *out, *conn)
	}
	return nil
}

func runPlainSeed(args []string) error {
	fs := flag.NewFlagSet("plain-seed", flag.ExitOnError)
	var (
		box = fs.String("box", "", "the dev box id")
		key = fs.String("verification-key", "", "the portal's public key, base64")
		out = fs.String("out", "", "the seed file")
	)
	_ = fs.Parse(args)
	if *box == "" || *key == "" || *out == "" {
		return fmt.Errorf("plain-seed needs -box, -verification-key and -out")
	}
	changed, err := plainSeed(*out, *box, *key)
	if changed {
		fmt.Printf("hosted dev box %s: no connection file, so the seed is back to the plain form\n", *box)
	}
	return err
}

func runSyncState(args []string) error {
	fs := flag.NewFlagSet("sync-state", flag.ExitOnError)
	var (
		db   = fs.String("db", "", "the brain's database")
		seed = fs.String("seed", "", "the seed file")
	)
	_ = fs.Parse(args)
	if *db == "" || *seed == "" {
		return fmt.Errorf("sync-state needs -db and -seed")
	}
	msgs, err := syncState(*db, *seed)
	for _, m := range msgs {
		fmt.Println(m)
	}
	return err
}

func runCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	var (
		db    = fs.String("db", "", "the brain's database")
		seed  = fs.String("seed", "", "the seed file")
		brain = fs.String("brain", "http://127.0.0.1:8080", "the brain's address")
		wait  = fs.Duration("wait", 60*time.Second, "how long to wait for the brain and its registration")
	)
	_ = fs.Parse(args)
	if *db == "" || *seed == "" {
		return fmt.Errorf("check needs -db and -seed")
	}
	return check(context.Background(), checkOptions{DB: *db, Seed: *seed, Brain: *brain, Wait: *wait, Out: os.Stdout})
}
