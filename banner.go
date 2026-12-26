package main

import "io"

// banner is the CLI banner shown by a bare `forge`. Plain ASCII, monochrome,
// no color codes, so it reads the same in a log and on a terminal.
const banner = `
            _.--""""--._
   .  '  *  |  F O R G E |  *  .
       ____/ ___________ \____
      |______________________|
          \____________/
    ==============================
    a self-hosted git server
`

// printBanner writes the banner and the short usage list.
func printBanner(w io.Writer) {
	io.WriteString(w, banner)
	io.WriteString(w, `
  forge -addr :8080                run the server (see README.md)
  forge -create-user NAME          create a user and print a token
  forge board show REPO [--json]   show a repo board
  forge repo create NAME [--json]  create a repo
`)
}
