# baseveo-cli

CLI développeur de Baseveo (`baseveo`) : initialiser un projet, lancer sa pile en local, écrire et appliquer ses migrations, générer les schémas zod de ses tables pour le SDK.

Fait partie de Baseveo, une plateforme backend-as-a-service open source. Vue d'ensemble : `baseveo-docs/architecture.md`.

## Démarrer un projet

Prérequis : Docker avec le plugin compose.

```bash
cd mon-app
baseveo init      # crée baseveo/ : config.yaml, .env (secrets générés), migrations/
baseveo start     # lance la pile du projet et affiche son URL et ses clés
```

`init` écrit :

- `baseveo/config.yaml`, à committer : identifiant du projet, ports locaux (API 54400, Postgres 54401), schéma exposé (`public`) et, sous `auth`, `anonymous_sign_in` (`false` par défaut ; `true` ouvre la connexion anonyme, décision 0023) ;
- `baseveo/.env`, en `0600` et ignoré par git : mots de passe Postgres, paire de clés qui signe les jetons d'accès (`JWT_SIGNING_KEY`, pour auth seul, et `JWT_PUBLIC_KEYS`, pour auth, gateway et realtime, voir la décision 0015), clés `anon` et `service_role`, secrets du gateway envers chaque service, clé `MFA_ENCRYPTION_KEY` qui chiffre les seconds facteurs (pour auth seul), tous tirés au hasard pour ce projet ;
- `baseveo/.gitignore` et `baseveo/migrations/`.

Aucun service ne se connecte à Postgres en superutilisateur. `start` lance d'abord Postgres, puis le script `10-baseveo-users.sh` (le même que `baseveo-infra`), qui crée les rôles `anon`, `authenticated` et `service_role` et trois utilisateurs :

- `baseveo_api` (rest, storage, meta, ainsi que `db push` et `gen types`) : propriétaire de la base. L'éditeur SQL de Studio agit avec cet utilisateur : il ne lit ni le schéma `auth`, ni les fichiers du serveur, et ne lance aucun programme ;
- `baseveo_auth` (auth) : propriétaire du seul schéma `auth` ;
- `baseveo_realtime` (realtime) : agit en `baseveo_api`, avec en plus l'attribut `REPLICATION`.

Le superutilisateur `baseveo` (`POSTGRES_PASSWORD`) ne sert qu'à ce script. Le script est relancé à chaque `start` : sur un projet créé avant ces utilisateurs, `start` les crée et leur transfère les objets du superutilisateur. Les mots de passe de `baseveo/.env` sont aussi réappliqués à chaque `start`.

Chaque service n'accepte que les requêtes qui portent son propre secret, que seul le gateway lui envoie (`AUTH_SERVICE_SECRET`, `REST_SERVICE_SECRET`, `REALTIME_SERVICE_SECRET`, `STORAGE_SERVICE_SECRET`, `META_SERVICE_SECRET`) : un en-tête d'identité forgé envoyé directement à un service reçoit 401.

Sur un projet créé par une version plus ancienne du CLI, toute commande ajoute à la fin de `baseveo/.env` les secrets qui manquent à la pile actuelle, sans toucher aux autres lignes. Un projet créé avant la décision 0015 reçoit ainsi une paire de clés de signature ; sa ligne `JWT_SECRET` ne sert plus et peut être supprimée. Les jetons d'accès déjà émis sont refusés : il faut se reconnecter.

Chaque projet a sa propre pile Docker (`baseveo-<project_id>`) : plusieurs projets tournent côte à côte s'ils ont des ports différents. Seuls le gateway et Postgres sont publiés, sur `127.0.0.1` seulement. En local, le gateway accepte toutes les origines CORS : chaque appel doit quand même porter la clé du projet.

## Commandes

| Commande | Rôle |
| --- | --- |
| `baseveo init [--project-id id]` | Crée `baseveo/` ; l'identifiant vient du nom du dossier par défaut |
| `baseveo start [--source dossier]` | Lance la pile et attend qu'elle tourne |
| `baseveo stop` | Arrête la pile en gardant ses données |
| `baseveo status` | État des conteneurs, URL et clés |
| `baseveo migration new <nom>` | Crée `baseveo/migrations/<date UTC>_<nom>.sql` |
| `baseveo db push` | Applique les migrations en attente, toutes dans une transaction |
| `baseveo db reset [--yes] [--source dossier]` | Supprime lignes, utilisateurs et fichiers, relance la pile et applique toutes les migrations |
| `baseveo gen types [-o fichier]` | Écrit un schéma zod et un type par table et vue du schéma exposé |

`--workdir dossier` choisit la racine du projet, le dossier courant par défaut.

Les migrations appliquées sont notées dans `baseveo_migrations.schema_migrations`, à part de celles des services. Un nom sans schéma (`CREATE TABLE todos`) va dans le schéma exposé de `config.yaml`. Une migration déjà appliquée ne doit plus être modifiée : en écrire une nouvelle.

## Types pour le SDK

```bash
baseveo gen types -o src/database.ts
```

```ts
import { todosRow } from './database';

const { data } = await baseveo.from('todos', todosRow).select(); // data : TodosRow[]
```

Les entiers et `numeric` deviennent des nombres, `bool` des booléens, `json` et `jsonb` du JSON, les enums des `z.enum`, et tout le reste (dates, UUID, texte) des chaînes. Les colonnes des vues sont toujours nullables : Postgres ne garde pas leur `NOT NULL`.

Chaque fonction appelable par `/rest/v1/rpc` donne une définition `{ name, arguments, returns }` pour `baseveo.rpc` :

```ts
import { addTodoFunction } from './database';

const { data } = await baseveo.rpc(addTodoFunction, { title: 'lait' }); // data : TodosRow
```

Les arguments avec une valeur par défaut sont facultatifs. Le résultat est un tableau pour une fonction `SETOF` ou `TABLE`, `null` pour `void`, le schéma de la table pour un type ligne, un objet pour des paramètres `OUT`, et une valeur nullable sinon ; un `record` sans colonnes déclarées ou un type composite autre qu'une table donne `z.unknown()`. Les versions d'une fonction surchargée partagent une définition, avec des unions. Les fonctions que rest ne peut pas appeler (variadiques, arguments sans nom, procédures) sont ignorées.

## Installer

Binaires pour macOS, Linux et Windows (amd64, arm64) dans les releases GitHub de `baseveo-cli`, avec leurs sommes SHA-256 dans `SHA256SUMS`.

## Images des services

`start` utilise les images `ghcr.io/baseveo/baseveo-<service>`, à la version du CLI (`latest` pour un CLI de développement). Tant que les repos sont privés, les images le sont aussi : `docker login ghcr.io` avec un jeton GitHub qui a `read:packages`.

Pour lancer les services d'un dossier de sources au lieu des images publiées, `--source` les construit depuis un dossier qui contient les repos `baseveo-gateway`, `baseveo-auth`, `baseveo-rest`, `baseveo-realtime`, `baseveo-storage` et `baseveo-meta` :

```bash
baseveo start --source ~/code/baseveo
```

## Projets cloud

L'offre cloud n'existe pas encore. `db push` et `gen types` ciblent la pile locale ; `baseveo login` et `baseveo link` ajouteront un projet cloud comme autre cible, sans changer les autres commandes (décision 0008).

## Développer le CLI

```bash
make check
```

Tests d'intégration (fichiers dans des dossiers temporaires, catalogue et migrations sur un Postgres jetable) :

```bash
docker run -d --rm --name baseveo-cli-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55472:5432 postgres:18
BASEVEO_CLI_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55472/postgres?sslmode=disable' make test-integration
docker stop baseveo-cli-test-db
```

## Licence

Apache-2.0, voir `LICENSE`. Contributions signées avec `git commit -s` (DCO), voir `baseveo-docs/CONTRIBUTING.md`.
