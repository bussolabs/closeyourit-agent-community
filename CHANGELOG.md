# Changelog

## [Unreleased]

## [0.15.2] - 2026-12-30

### Fixed

- **Gli aggiornamenti di sicurezza partono dall'elenco di oggi.** Prima di installare l'agente rilegge quali aggiornamenti esistono. Se non ci riesce installa quelli già noti e lo scrive nell'esito. (CYAG-35)

## [0.15.1] - 2026-12-29

### Fixed

- **Gli aggiornamenti di sicurezza aspettano se il server sta già installando altro.** L'agente riprova per circa dieci minuti invece di fallire subito. Se non si libera, il pannello dice che l'installatore era occupato. (CYAG-33)

## [0.15.0] - 2026-12-16

### Added

- **L'agente manda al pannello le porte aperte del server.** Su Linux ogni invio elenca le porte in ascolto, con indirizzo, programma e container. La riga di comando non viene mai mandata. Si spegne con `SKIP_PORTS=true`. (CYAG-25)

## [0.14.0] - 2026-12-02

### Security

- **Ogni rilascio è firmato, anche quello della copia pubblica.** L'elenco delle impronte dei programmi porta una firma legata al flusso di rilascio del progetto, senza chiavi da custodire; il README spiega come verificarla. (CYAG-30)
- **Un programma alterato non arriva sui server.** Tutti gli aggiornamenti controllano prima la firma e poi l'impronta del pacchetto scaricato; se una delle due non torna si fermano scrivendo il motivo e nessun server viene toccato. I rilasci precedenti, non firmati, vengono rifiutati. (CYAG-30)
- **L'aggiornamento dei tre server fuori rete accetta solo server con chiavi già note** e sul posto confronta l'impronta del programma copiato, non solo la versione. (CYAG-30)
- **Il container parte da componenti fissati e gira senza permessi da amministratore.** All'avvio passa all'utente dell'agente la cartella dei dati già salvati, così un aggiornamento automatico conserva lo stesso server nel pannello. (CYAG-30)
- **Gli esempi a container leggono Docker attraverso un intermediario in sola lettura**, che lascia passare solo le letture del monitoraggio. Le installazioni col vecchio esempio continuano a vedere i container. (CYAG-30)

### Fixed

- **Se la cartella dei dati dichiarata non è scrivibile l'agente si ferma con un messaggio chiaro**, invece di scrivere in una cartella che sparisce al riavvio del container. (CYAG-30)

## [0.13.0] - 2026-12-02

### Security

- **Il servizio gira con i primi limiti di sistema.** Un nuovo file accanto al servizio impedisce all'agente di cambiare il modo di eseguire e di prendersi la precedenza assoluta sul processore. Gli altri limiti restano fuori perché varrebbero anche per gli aggiornamenti lanciati dal pannello: il file li elenca, ciascuno con il motivo. (CYAG-29)
- **I server già installati ricevono i limiti dal rilascio della flotta.** Prima i due server di prova, poi gli altri; su ogni server i limiti vengono tolti da soli se l'agente non riparte o se nel suo registro compaiono nuovi errori di permesso. (CYAG-29)

## [0.12.1] - 2026-11-29

### Fixed

- **L'aggiornamento completo non si ferma più su un elenco dei pacchetti vecchio.** Se un pacchetto non si scarica, l'agente rinfresca l'elenco e riprova una volta; se il rinfresco non riesce si ferma e lo dice. (CYAG-31)
- **Un aggiornamento completo fallito spiega perché.** Il pannello mostra, oltre al codice, le ultime righe di errore del programma di aggiornamento. (CYAG-31)

## [0.12.0] - 2026-11-13

### Fixed

- **L'agente rallenta quando CloseYourIt glielo chiede.** Non riprova più subito tre volte: aspetta il tempo indicato dal servizio, al massimo 15 minuti, e se il tempo non è indicato riprova al giro successivo. (CYAG-28)
- **Dopo un riavvio di tutta la flotta i server non inviano più nello stesso istante.** Il primo invio resta immediato; quelli regolari partono in un momento casuale del minuto. (CYAG-28)
- **Una risposta enorme alla richiesta di azioni non fa più crescere la memoria.** L'agente ne legge al massimo 64 KB, come già fa per gli invii dei dati. (CYAG-28)

## [0.11.5] - 2026-11-11

### Fixed

- **Un esito rifiutato dal pannello non blocca più le azioni nuove.** Se il pannello non potrà mai accettare l'esito di un'azione (per esempio dopo aver tolto e riaggiunto il server), l'agente lo abbandona, lo segnala come errore nei registri e riprende a eseguire le richieste nuove senza interventi a mano. Rete assente, errori del pannello o credenziale non valida restano problemi passeggeri: l'esito resta salvato e viene ritentato. (CYAG-27)
- **Strumenti di base aggiornati.** Go passa alla 1.26.11, che chiude una falla nota nella gestione delle richieste HTTP. (CYAG-27)

## [0.11.4] - 2026-11-11

### Fixed

- **Un'azione dal pannello non parte mai due volte.** Se l'agente si ferma a metà di un aggiornamento o di un riavvio, alla ripartenza non lo ripete: il pannello lo mostra come non riuscito, con un messaggio che dice che è stato interrotto. (CYAG-26)

## [0.11.3] - 2026-10-21

### Fixed

- **L'agente si scarica senza accesso ai nostri sistemi.** Ogni versione esce anche sulla copia pubblica su GitHub, con i file per Linux e l'immagine Docker. Aggiornati anche gli strumenti di base, che avevano falle note. (CYAG-24)

## [0.11.2] - 2026-10-07

### Fixed

- **La copia pubblica dell'agente supera di nuovo i controlli di rilascio.** Passando da un passo all'altro gli script perdevano il permesso di esecuzione e la verifica si fermava. Ora la copia viaggia in un unico archivio che conserva i permessi.

## [0.11.1] - 2026-10-07

### Fixed

- **La copia pubblica dell'agente torna a uscire a ogni rilascio.** Un test citava un indirizzo interno e il controllo che protegge la copia pubblica bloccava la pubblicazione. (CYAG-23)

## [0.11.0] - 2026-10-07

### Changed

- **Gli agent della flotta passano ad app.closeyour.it con un comando.** Il rollout sposta l'indirizzo del server su ogni macchina, e se una non risponde torna da sola a www. (CYRA-995)

### Fixed

- **L'agente non scrive più file con nome fisso in /tmp.** Lo stato di salute sta nella cartella dati dell'agente e un collegamento piantato al suo posto viene rifiutato. Un server senza cifratura è accettato solo su localhost e il rollout verifica la chiave del bastion invece di fidarsi ogni volta. (CYAG-23)

## [0.10.0] - 2026-10-01

### Added

- **I tre computer fuori dalla flotta si aggiornano con un comando.** DGX e i due Mac vivono su
  un'altra rete e vogliono programmi diversi: restavano indietro senza che nessuno se ne
  accorgesse. Ora c'e' una procedura sola, che salta chi e' gia' aggiornato e torna indietro da
  sola se qualcosa va storto.

### Changed

- **L'agent pesa meno sul server.** Il conteggio degli aggiornamenti disponibili non si rifà più ogni minuto: si rifà quando i pacchetti cambiano, o al massimo dopo un'ora. Dopo un aggiornamento il numero cambia subito. (CYAG-21)

## [0.9.7] - 2026-09-14

### Fixed

- **Un server a cui vengono rifiutate le credenziali si ricollega da solo.** Prima smetteva di mandare dati per sempre e serviva un intervento a mano sulla macchina. Ora rifà la registrazione al giro successivo. (CYAG-19)
- **Gli invii falliti dicono il motivo.** Nel registro compare anche il codice restituito dal server, così si distingue un dato troppo grande da uno scritto male. (CYAG-19)
- **I controlli automatici tornano a girare su ogni proposta di modifica.** Le verifiche erano ferme e le modifiche passavano senza prova. Ora ogni proposta viene controllata prima di essere unita. (CITM-8)

## [0.9.6] - 2026-09-07

### Fixed

- Report systemd services that fail before their first successful activation.
- Clear the failed-service count when a never-started service returns to inactive.
