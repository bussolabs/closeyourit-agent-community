# Proposta: blocco `data.ports` per servers-sample v1 (CYAG-25)

Il contratto canonico vive in `closeyourit-docs` (`contracts/servers-sample/v1`) e la copia in
`../../v1` è legata a un suo commit da `../../LOCK.json`: non si modifica qui. Finché il canonico non
descrive le porte in ascolto, questa cartella ne tiene la descrizione proposta, e
`internal/pusher/contract_test.go` la usa come oracolo per il blocco `data.ports` che l'agent produce.

## Da portare nel canonico

- `$defs.listening_port` e `$defs.ports` di `schema.json` vanno in `v1/schema.json`, con
  `"ports": { "$ref": "#/$defs/ports" }` sotto `combined_data.properties` (facoltativo, come `systemd`).
- `fixtures/valid/*.json` e `fixtures/invalid/*.json` diventano fixture del bundle, con
  `"definition": "ports"` nel `manifest.json`.
- Poi si rigenerano i checksum, si ri-pinna `LOCK.json` qui e si cancella questa cartella: il test
  `TestPortsProposalIsNotYetCanonical` diventa rosso apposta quando il canonico descrive `ports`.

## Semantica

- `data.ports` **assente** = non raccolto (agent vecchio, `SKIP_PORTS=true`, sistema non Linux,
  tabelle del kernel illeggibili): il server non deve dedurne nulla. `[]` = raccolto, nessuna porta in
  ascolto: ogni porta vista prima è sparita.
- Ogni elemento è una porta TCP in `LISTEN`, unica per indirizzo e porta, ordinata per porta e poi per
  indirizzo, al più 200 elementi (`maxListeningPorts` in `internal/agent/ports.go`).
- `a` indirizzo IPv4 o IPv6 (`0.0.0.0` e `::` = tutti gli indirizzi della famiglia); `p` porta.
- `n` è **solo** il nome breve del programma (`/proc/<pid>/comm`, al più 15 caratteri), mai la riga di
  comando, che può contenere password: un oggetto con `cmd`, `cmdline` o `args` viola il contratto.
  Assente quando il proprietario non è visibile (agent senza root, processo in un altro namespace).
- `c` è il nome del container che tiene la porta (dal cgroup del processo o dalle porte pubblicate).
- `pub: true` segna una porta che un container dichiara pubblicata senza che sull'host si veda
  qualcuno in ascolto (Docker senza userland proxy); assente = `false`.
