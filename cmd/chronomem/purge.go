package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/brexcodelabs/chronomem/internal/config"
	"github.com/brexcodelabs/chronomem/internal/purge"
)

const minSearch = 6

// runPurge usa o dono do banco: o papel do servidor não pode apagar nada.
func runPurge(ctx context.Context, args []string, getenv func(string) string, in io.Reader, out io.Writer) error {
	flags := newFlags("purge")
	find := flags.Bool("find", false, "lê um texto da entrada e lista os episódios que o contêm")
	confirm := flags.Bool("confirm", false, "apaga; sem isto, só mostra o que sairia")
	positional := 1
	for _, arg := range args {
		if arg == "--find" || arg == "-find" {
			positional = 0
		}
	}
	if err := parse(flags, args, positional); err != nil {
		return err
	}
	if *find && *confirm {
		return errors.New("--find só procura; para apagar, informe o episódio")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	dsn, err := config.DatabaseURL(getenv)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("conectar ao banco: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if *find {
		return findEpisodes(ctx, conn, in, out)
	}
	return purgeEpisode(ctx, conn, flags.Arg(0), *confirm, out)
}

// O texto vem pela entrada, e não como argumento, para o segredo não ficar no histórico do terminal.
func findEpisodes(ctx context.Context, conn *pgx.Conn, in io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("ler texto: %w", err)
	}
	text := strings.TrimSpace(line)
	if len([]rune(text)) < minSearch {
		return fmt.Errorf("digite pelo menos %d caracteres do texto que vazou", minSearch)
	}
	found, err := purge.Find(ctx, conn, text)
	if err != nil {
		return err
	}
	for _, e := range found {
		fmt.Fprintf(out, "%s  %s  %s  %s\n", e.ID, e.OccurredAt.Local().Format("02/01/2006 15:04"), e.Project, e.Agent)
	}
	if len(found) == 0 {
		fmt.Fprintln(out, "nenhum episódio contém esse texto")
	}
	return nil
}

func purgeEpisode(ctx context.Context, conn *pgx.Conn, id string, confirm bool, out io.Writer) error {
	report, err := purge.Episode(ctx, conn, id, confirm)
	if err != nil {
		return err
	}
	verb := "sairia da memória"
	if confirm {
		verb = "saiu da memória"
	}
	fmt.Fprintf(out, "Episódio de %s, projeto %s.\n", report.IngestedAt.Local().Format("02/01/2006 15:04"), report.Project)
	for _, item := range report.Items {
		if item.Erased {
			fmt.Fprintf(out, "[%d] só existia por causa dele: %s\n", item.Ref, verb)
		} else {
			fmt.Fprintf(out, "[%d] tem outra prova e fica. Leia o texto: se ele repete o segredo, retire no painel e apague também os outros episódios dele\n", item.Ref)
		}
	}
	for _, item := range report.Orphans {
		fmt.Fprintf(out, "[%d] tinha sido trocado por um item apagado e fica sem valor atual: %s. Dite de novo o valor que vale hoje\n", item.Ref, item.Title)
	}
	if !confirm {
		fmt.Fprintln(out, "Nada foi apagado. Para apagar, repita com --confirm antes do id.")
		return nil
	}
	fmt.Fprintf(out, `Texto do episódio apagado do banco. Falta, nesta ordem:
1. Troque a credencial agora. Ela saiu da sua máquina, e apagar a cópia não a torna segura.
2. As cópias de segurança feitas de %s até agora ainda têm o texto. Faça uma nova e apague essas:
   systemctl start chronomem-backup
   restic snapshots --tag chronomem
   restic forget --prune ID [ID ...]
3. Na máquina do agente, com os agentes fechados, apague as cópias locais:
   rm -rf ~/.local/state/chronomem/{blobs,turns,index,anchors,roots,spool}
   Isso também descarta turnos que ainda não foram enviados; confira antes com chronomem spool.
`, report.IngestedAt.Local().Format("02/01/2006 15:04"))
	return nil
}
