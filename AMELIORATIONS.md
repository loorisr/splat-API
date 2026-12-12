# Revue du code : bugs et améliorations

Revue du 11/12/2026 (commit `fbe227f`). Elle couvre le backend Go (`backend/`), le front Vue (`src/`), Docker et la CI.
Les comportements de `signalserver` cités ont été vérifiés dans le fork `loorisr/Signal-Server`.

**Corrections : 12/12/2026.** Chaque point porte son état : ✅ corrigé ou 🟨 corrigé en partie (ce qui reste est indiqué).

Légende : 🔴 bug avec un impact fonctionnel · 🟠 sécurité ou robustesse · 🟡 front-end ou UX · 🔵 build, Docker ou CI · ⚪ documentation ou nettoyage

## À corriger en premier

| # | Problème | Fichier | État |
|---|----------|---------|------|
| 1 | Sur la côte, une tuile DEM absente (en mer) fait échouer toute la simulation | `backend/splat.go:271` | ✅ |
| 2 | Le statut d'une tâche expire au bout de 300 s : le front reste bloqué sur « Running » | `backend/store.go`, `backend/handler.go:37` | ✅ |
| 3 | Aucun timeout sur `signalserver`, alors que `jobTimeout` est déclaré mais jamais utilisé | `backend/splat.go:189` | ✅ |
| 4 | `tx_gain: 0` / `rx_gain: 0` envoyés par le client sont remplacés par 1 dB | `backend/models.go:113` | ✅ |
| 5 | `rx_gain`, `min_dbm` et `max_dbm` sont acceptés par l'API mais n'ont aucun effet sur la carte | `backend/splat.go:121` | ✅ |

---

## 🔴 Bugs

### ✅ 1. Les tuiles DEM absentes (mer) font échouer la simulation
`ensureDEM` renvoie une erreur sur un 404 S3 (`splat.go:271`), et `CoveragePrediction` abandonne alors toute la tâche.
Le dataset Copernicus ne contient pas de tuile pour les zones entièrement maritimes : un émetteur côtier avec un rayon de 30 km échoue donc presque toujours.
Pourtant, `signalserver` gère déjà ce cas (`src/inputs.cc:559` : *« A missing tile is normal over the sea »*, le terrain y est supposé plat au niveau de la mer).

**Correctif :** sur un 404, journaliser l'absence et continuer sans erreur. Mémoriser aussi l'absence (fichier marqueur `<tuile>.missing`, ou un set en mémoire) pour ne pas réinterroger S3 à chaque simulation.

> **Fait :** un 404 S3 est journalisé et ignoré. L'absence est mémorisée en mémoire et par un fichier `<tuile>.missing` dans `DEM_DIR`. Test : `TestEnsureDEMMissingTile`.

### ✅ 2. Le statut expire pendant les tâches longues
Le store applique un TTL de 300 s à chaque clé. `:status` n'est écrit qu'à la création (`handler.go:37`), puis à la toute fin : les mises à jour de progression ne rafraîchissent que `:progress`.
Une tâche qui dépasse 5 minutes au total (file d'attente derrière le sémaphore + téléchargements + calcul, par exemple en haute résolution avec 100 km de rayon) fait donc répondre `/status` en **404 « Task not found »**. Côté front, l'exception est perdue (voir #6) et le bouton reste sur « Running ».

**Correctif :** remplacer les clés `taskID+":status"`, `":progress"`, `":error"`, `taskID` par une seule entrée typée, dont le TTL est rafraîchi à chaque mise à jour :
```go
type Task struct {
    Status   string // processing | completed | failed
    Progress int
    Error    string
    Result   []byte
    Updated  time.Time
}
```
Ce changement supprime aussi les `interface{}` et l'assertion `geotiff.([]byte)` (`handler.go:95`), qui panique si le type est faux.

> **Fait :** `TaskStore` stocke une `Task` typée par tâche. Son TTL (`TASK_TTL`, 10 min par défaut) repart à chaque mise à jour de progression. `/status` renvoie aussi `error` quand la tâche échoue. Test : `TestStoreTTLRefreshedOnUpdate`.

### ✅ 3. Pas de timeout sur `signalserver` (régression par rapport au backend Python)
`exec.Command(...).Output()` (`splat.go:189`) n'a pas de délai. Le champ `jobTimeout` (120 s) n'est utilisé que dans un log, alors que la version Python appliquait bien `timeout=self._job_timeout`.
Un process bloqué garde le sémaphore (capacité 1) **indéfiniment**, et toutes les tâches suivantes restent en attente pour toujours.

**Correctif :**
```go
ctx, cancel := context.WithTimeout(context.Background(), s.jobTimeout)
defer cancel()
cmd := exec.CommandContext(ctx, command[0], command[1:]...)
// ...
if ctx.Err() == context.DeadlineExceeded { return nil, fmt.Errorf("splat timed out after %s", s.jobTimeout) }
```
Un timeout de 120 s est sans doute trop court pour le mode HD à 100 km : le rendre configurable (`JOB_TIMEOUT`).

> **Fait :** `exec.CommandContext` avec `JOB_TIMEOUT` (10 min par défaut, configurable). L'attente du sémaphore s'interrompt aussi à l'arrêt du serveur.

### ✅ 4. Valeurs par défaut appliquées aux zéros explicites
`applyDefaults` (`models.go:108`) ne distingue pas « champ absent » de « champ égal à 0 » :
- `tx_gain: 0` → **1 dB**, alors que la validation accepte `>= 0` ;
- `rx_gain: 0` → **1 dB** ;
- `signal_threshold: 0` → -100 ;
- `situation_fraction: 0` / `time_fraction: 0` → 50 / 90, ce qui contourne silencieusement la validation `[1, 100]`.

**Correctif :** remplir les défauts **avant** le décodage. Le JSON n'écrase alors que les champs présents, et les pointeurs (`*float64`) deviennent inutiles :
```go
func (r *CoveragePredictionRequest) UnmarshalJSON(data []byte) error {
    type alias CoveragePredictionRequest
    a := alias(defaultRequest()) // struct déjà rempli avec les valeurs par défaut
    if err := json.Unmarshal(data, &a); err != nil { return err }
    *r = CoveragePredictionRequest(a)
    return nil
}
```

> **Fait :** `UnmarshalJSON` part de `defaultRequest()`. Les champs pointeurs sont devenus des valeurs simples, et un `null` JSON garde la valeur par défaut. Test : `TestDefaultsApplyOnlyToMissingFields`.

### ✅ 5. Paramètres acceptés mais sans effet sur le résultat
- **`rx_gain`** : dans `signalserver`, `-rxg` ne sert qu'au rapport texte point à point (`cmdline.cc:94` : *« optional for PPA text report »*). Le gain de réception n'a donc **aucun effet sur la carte**. L'aide de `-erp` indique d'ailleurs *« Tx Total Effective Radiated Power in Watts (dBd) inc Tx+Rx gain »*.
- **`min_dbm` / `max_dbm`** : ces champs ne sont jamais transmis à `signalserver`. L'échelle de couleurs est en réalité `[signal_threshold, 0 dBm]` (`outputs.cc:213`). Dans l'UI, le panneau *Display* affiche donc des bornes fausses dès qu'on modifie ces champs.
- **dBi ou dBd (à vérifier)** : `-erp` attend une ERP en dBd, et `signalserver` ajoute 2,14 dB en sortie dBm (`outputs.cc:676`). Si les gains saisis sont en dBi (le cas habituel), la puissance reçue est surestimée de 2,14 dB.

**Correctif proposé** (attention : les résultats changeront par rapport à Meshtastic Site Planner) :
```go
erpDbm := req.TxPower + req.TxGain + req.RxGain - *req.SystemLoss - 2.14 // gains en dBi
erpWatts := math.Pow(10, (erpDbm-30)/10)
```
Pour `min_dbm` / `max_dbm`, deux options : ajouter des options `-scalemin` / `-scalemax` au fork, ou retirer ces champs de l'UI et afficher l'échelle réelle `[rx_sensitivity, 0]`.

> **Fait :** le facteur 2,14 dB est confirmé dans le fork (`models/los.cc:473` : `dbm_const = 30 + 10·log10(erp) + 2.14`). L'ERP envoyée vaut désormais `tx_power + tx_gain + rx_gain − system_loss − 2,14` (gains en dBi), voir `erpWatts`. **Les niveaux changent :** +gain RX −2,14 dB par rapport à avant et à Meshtastic Site Planner. `-rxg` n'est plus transmis.
> `min_dbm` / `max_dbm` restent acceptés par l'API pour la compatibilité, mais sont ignorés (et documentés comme tels). Dans l'UI, les champs ont disparu et le panneau *Display* affiche l'échelle réelle `[sensibilité, 0 dBm]`.

### ✅ 6. Front : les erreurs de polling ne sont jamais rattrapées
Dans `store.ts`, `pollStatus` est relancé par `setTimeout` (`store.ts:304`), hors du `try/catch` de `runSimulation`. Une erreur réseau, un 404 (voir #2) ou un échec de `parseGeoraster` produit une *unhandled rejection*, et `simulationState` reste à `'running'` : le bouton est désactivé jusqu'au rechargement de la page.
Autres points :
- lorsque le statut vaut `failed`, le message d'erreur du backend n'est jamais affiché, seul « Failed » apparaît ;
- une erreur 400 de validation n'apparaît que dans la console ;
- le polling n'a pas de durée maximale ;
- `simulationState = 'completed'` est fixé **avant** le téléchargement du GeoTIFF (`store.ts:277`), si bien que le bouton se réactive trop tôt et permet une double soumission.

**Correctif :** une boucle `async` avec `await sleep(1000)` dans le même `try/catch`, un `finally` qui remet l'état à jour, et un message d'erreur visible (toast Bootstrap ou alerte dans l'offcanvas).

> **Fait :** `runSimulation` est une boucle `async` dans un seul `try/catch`, avec une durée maximale de 30 min. Les erreurs (validation 400, `failed` avec le message du backend, réseau, 404) s'affichent dans une alerte de l'offcanvas. L'état `completed` n'est posé qu'après l'ajout du raster, et une double soumission est ignorée.

### ✅ 7. Téléchargement DEM non atomique et sans timeout
`splat.go:265-283` :
- `http.Get` utilise le client par défaut, **sans timeout** : une connexion S3 bloquée immobilise la tâche pour toujours (la version Python avait `timeout=60`) ;
- `os.Create(tilePath)` écrit directement dans le chemin final. Si `io.Copy` échoue, un fichier **tronqué** reste en place et sera servi comme un « DEM hit » à toutes les simulations suivantes ;
- l'erreur de `f.Close()` est ignorée.

**Correctif :** utiliser `http.Client{Timeout: 2*time.Minute}`, écrire dans `tilePath + ".part"`, puis faire `Close()` (en vérifiant l'erreur) et `os.Rename` vers le chemin final.

> **Fait :** `http.Client{Timeout: 2 min}`, écriture dans un `*.part` temporaire, vérification de `Close()`, puis `os.Rename`. Test : `TestEnsureDEMDownloadIsAtomic`.

---

## 🟠 Sécurité et robustesse

### ✅ 8. Path traversal via `antenna_pattern`
`filepath.Join(s.antennaDir, *req.AntennaPattern)` (`splat.go:158`) accepte `../../etc/...`. `signalserver` lira alors des fichiers `.az`/`.el` hors du répertoire des antennes.
**Correctif :** n'accepter qu'un nom de base (`^[A-Za-z0-9._-]+$` et `filepath.Base(v) == v`), vérifier dans `Validate()` que `<nom>.az` existe, et renvoyer un 400 sinon. On pourrait aussi exposer `GET /antennas` pour lister les diagrammes disponibles.

> **Fait :** `Validate()` n'accepte qu'un nom de base (`^[A-Za-z0-9._-]+$`, sans `.` initial), et le handler renvoie 400 si `<nom>.az` n'existe pas dans `ANTENNA_DIR`. `GET /antennas` n'a pas été ajouté.

### ✅ 9. File d'attente illimitée (DoS facile)
Chaque `POST /predict` lance une goroutine sans limite. Les téléchargements DEM, qui se font avant le sémaphore, tournent tous en parallèle. Une rafale de requêtes HD peut donc remplir le disque (une tuile 30 m peut peser plusieurs dizaines de Mo), saturer la bande passante et la mémoire (les résultats sont gardés en RAM).
**Correctif :** une file bornée (un `chan` de capacité N plus un pool de workers) qui renvoie `503`/`429` quand elle est pleine, et `http.MaxBytesReader` sur le corps de la requête (quelques Ko suffisent).

> **Fait :** au plus `MAX_QUEUED_TASKS` tâches en cours (10 par défaut), au-delà `/predict` renvoie `429` avec `Retry-After`. `http.MaxBytesReader` limite le corps à 64 Kio. Les téléchargements concurrents d'une même tuile sont mutualisés.

### ✅ 10. Serveur HTTP sans timeouts ni arrêt propre
`http.Server{Addr: ":8080"}` (`main.go:63`) n'a pas de `ReadHeaderTimeout`, ce qui l'expose au slowloris (règle gosec G112). Rien ne gère non plus `SIGTERM` : au `docker stop`, les tâches en cours sont tuées sans être marquées `failed`.
**Correctif :** définir `ReadHeaderTimeout: 10*time.Second` et `IdleTimeout`, puis `signal.NotifyContext` suivi de `server.Shutdown(ctx)`.

> **Fait :** `ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s, `IdleTimeout` 2 min. `signal.NotifyContext` (SIGINT/SIGTERM) annule les tâches en cours (`signalserver` est tué, la tâche passe en `failed` : « server shutting down »), puis `server.Shutdown`. Port configurable (`PORT`).

### ✅ 11. CORS invalide et trop permissif
`Access-Control-Allow-Origin: *` combiné à `Allow-Credentials: true` (`main.go:76-79`) est une combinaison rejetée par les navigateurs. Comme l'UI est servie depuis la même origine, désactiver CORS par défaut et le rendre configurable (`CORS_ORIGINS`).

> **Fait :** CORS désactivé par défaut. `CORS_ORIGINS` accepte une liste d'origines (renvoyée avec `Vary: Origin`) ou `*`, jamais avec `Allow-Credentials`. Test : `TestCORS`.

### ✅ 12. Listing des répertoires statiques
`http.FileServer` (`main.go:93`) liste le contenu de `/assets/` et `/colormaps/`. C'est peu grave, mais facile à éviter : renvoyer 404 sur les répertoires, ou servir `index.html` à leur place.

> **Fait :** les répertoires répondent 404. `/assets/*`, dont les noms sont hachés, est servi avec un cache `immutable`. Test : `TestSpaFileServerHidesDirectories`.

### ✅ 13. Bootstrap chargé deux fois, depuis un CDN sans SRI
`index.html:6` charge `bootstrap.bundle.min.js` depuis jsDelivr **sans `integrity`**, et `App.vue:91` importe déjà le même bundle (plus `import * as bootstrap` dans `Transmitter.vue`). Deux instances de Bootstrap enregistrent chacune leurs handlers `data-bs-toggle`, d'où un risque de dropdowns qui s'ouvrent puis se referment aussitôt.
**Correctif :** supprimer la balise `<script>` CDN.

> **Fait :** la balise CDN est supprimée. `App.vue` importe le build ESM `bootstrap`, le même module que celui de `Transmitter.vue` : les handlers ne sont enregistrés qu'une fois.

---

## 🟡 Front-end et UX

14. ✅ **Objets Leaflet dans l'état réactif Pinia** (`store.ts:19` : `map`, `currentMarker`, `rasterLayer`, `raster`). Vue enveloppe ces objets dans des Proxy, ce qui pose des problèmes connus avec Leaflet (erreurs pendant les animations de zoom, comparaisons d'identité dans `hasLayer`) et coûte en performance sur les rasters. Utiliser `markRaw()` ou garder ces objets hors du `state`.
    > **Fait :** `map`, `currentMarker`, les rasters et les `GeoRasterLayer` sont enveloppés dans `markRaw()`.

15. ✅ **La progression n'est pas affichée**, alors que `/status` la renvoie. Ajouter une barre de progression, et afficher « en file d'attente » quand la progression reste bloquée à 45 %.
    > **Fait :** barre de progression sous le bouton, avec la phase en cours (« Downloading terrain », « Queued or computing coverage », « Finishing »).

16. ✅ **Le marqueur n'est pas synchronisé avec les champs lat/lon** : une saisie manuelle ne le déplace pas. Il est aussi retiré après chaque simulation (`store.ts:289`) et ne réapparaît qu'avec « Set with Map ». Ajouter un `watch` sur `tx_lat`/`tx_lon`.
    > **Fait :** un `watch` sur `tx_lat`/`tx_lon` déplace le marqueur (en ignorant les saisies vides ou hors bornes), « Set with Map » ne fait plus que modifier les coordonnées, et le marqueur reste affiché après une simulation.

17. ✅ **Incohérences entre l'UI et l'API** :
    - fréquence max : 20 000 dans l'UI, 30 000 dans l'API (`Transmitter.vue:30`) ;
    - `tx_power` : le minimum UI de 0,001 W correspond à 0 dBm, que le backend **rejette** (`tx_power > 0`). Plus largement, une puissance négative en dBm (< 1 mW) est valide physiquement, mais refusée ;
    - `Display.vue:12` indique « default: -30.0 » alors que la valeur par défaut est 0 ; le champ `max_dbm` est stylé comme s'il était désactivé ;
    - « Ground Dielectric (V/m) » : la constante diélectrique n'a pas d'unité.
    > **Fait :** fréquence max 30 000 ; `tx_power` accepte désormais −60 à 90 dBm côté API (minimum UI 1 µW) ; les champs `min_dbm`/`max_dbm` ont disparu (voir #5) ; libellé « Ground Relative Permittivity » ; gains libellés en dBi.

18. ✅ **La liste des colormaps est dupliquée 4 fois** (`models.go`, `store.ts`, `Display.vue`, `utils/generate_colorbars.py`). Côté front, la centraliser dans `types.ts` ou l'exposer via `GET /colormaps`.
    > **Fait :** côté front, une seule liste `COLORMAPS` dans `types.ts`, utilisée par le store et `Display.vue`. Le backend expose `GET /colormaps`. La liste reste aussi dans `models.go` et `utils/generate_colorbars.py`.

19. ✅ **Code et dépendances inutilisés** : `chirpyMarker` (`layers.ts`), ainsi que `leaflet.locatecontrol`, `vue3-popper` et `@vue/devtools-api`, qui ne sont importés nulle part.
    > **Fait :** `chirpyMarker` et les trois dépendances sont supprimés (`pnpm remove`).

20. ✅ Le script `build` fait `cp -r public/* app/ui`, ce qui est redondant puisque Vite copie déjà `public/` dans `outDir`. Le proxy Vite ne couvre pas `/health`.
    > **Fait :** `cp` retiré du script `build`. Le proxy Vite couvre `/health` et `/colormaps`.

21. 🟨 **Pistes d'amélioration** :
    - persister les paramètres dans `localStorage` (le `useLocalStorage` est commenté) ;
    - bouton de téléchargement du GeoTIFF d'un site ;
    - afficher la valeur en dBm au survol ou au clic sur la carte (georaster expose les valeurs).
    > **Fait :** paramètres persistés dans `localStorage` (fusionnés avec les valeurs par défaut au chargement) et bouton « GeoTIFF » par site. **Non fait :** la valeur en dBm au survol, car le GeoTIFF renvoyé contient des couleurs RGBA et non des dBm. Il faudrait que `signalserver` produise une bande de valeurs brutes.

---

## 🔵 Docker et CI

22. ✅ **Le bundle `app/ui/` est commité et n'est pas reconstruit dans le Dockerfile.** Rien ne garantit qu'il correspond à `src/`. Ajouter une étape `node:alpine` + `pnpm build` au Dockerfile et retirer `app/ui/` du dépôt, ou au minimum faire vérifier en CI que le bundle est à jour.
    > **Fait :** étape `node:24-alpine3.25` + `pnpm build` dans le Dockerfile, `app/ui/` retiré du dépôt et ajouté au `.gitignore`. La CI vérifie aussi le type-check et le build du front.

24. 🟨 **L'image `latest` publiée est compilée avec `-DSIGNALSERVER_ARCH=alderlake`** (AVX2/FMA). Elle plantera en `SIGILL` sur un CPU sans AVX2 (vieux Celeron ou Atom, certains VPS), et elle n'existe qu'en amd64. En faire un `ARG` avec une valeur par défaut portable (`x86-64-v2`) et publier un tag `-n100`,.
    > **Fait :** `ARG SIGNALSERVER_ARCH=x86-64-v2` par défaut. La CI publie `latest` (portable) et `latest-n100` (`alderlake`) via une matrice. `docker-compose.yml` garde `alderlake` pour le N100. **Non fait :** l'image arm64, qui demande une compilation QEMU (ou un runner ARM) et une autre valeur de `-march`.

25. ✅ Les images de base ne sont pas épinglées (`alpine:latest`, `golang:1-alpine`). `go mod tidy` est inutile dans le build (aucune dépendance).
    > **Fait :** `golang:1.27-alpine3.25`, `node:24-alpine3.25`, `alpine:3.25` ; `go mod tidy` retiré.

26. ✅ **`.dockerignore` minimal** : `node_modules/`, `.git/`, `archive/`, `src/`, `DEM/` partent dans le contexte de build. À compléter.
    > **Fait :** `.dockerignore` complété (`.git/`, `node_modules/`, `app/`, `archive/`, `DEM*/`, `utils/`…). `src/` reste dans le contexte, puisque l'UI est désormais construite dans l'image.

27. ✅ **Deux healthchecks incohérents** : le Dockerfile appelle `curl /health`, `docker-compose.yml` appelle `wget /`. Utiliser `wget -q --spider http://localhost:8080/health` (busybox) des deux côtés, ce qui permet de retirer `curl` de l'image.
    > **Fait :** `wget -q --spider http://localhost:8080/health` des deux côtés, `curl` retiré de l'image.

---

## ⚪ Documentation, configuration et nettoyage

29. ✅ **Le README est périmé** :
    - il parle encore de FastAPI et de `BackgroundTasks` ;
    - `SPLAT_PATH` devrait être `SPLAT_BINARY_PATH` ;
    - `TASK_TTL_SECONDS` est documenté mais **pas implémenté** (valeur codée en dur) ;
    - « Concurrent Jobs … (configurable) » est faux, et le « Job Timeout 120 s » n'est pas appliqué (#3) ;
    - « called via subprocess with generated configuration files » est faux ;
    - `cd splat_API` devrait être `cd splat-API`, et `docker-compose` devrait être `docker compose` ;
    - « ITWOM v3.0 » est annoncé alors que le modèle par défaut est ITM (1) ;
    - `tx_power ≥ 1 dBm` ne correspond pas à la validation `> 0` ;
    - `ANTENNA_DIR`, `min_dbm`, `max_dbm` et `time_fraction` ne sont pas documentés.
    > **Fait :** README réécrit sur ces points, avec un tableau des variables d'environnement, les nouveaux endpoints (`/colormaps`, `/health`), les codes d'erreur (400, 429) et la formule d'ERP.

30. ✅ **Rendre configurables** par variables d'environnement : `MAX_CONCURRENT_JOBS`, `JOB_TIMEOUT`, `TASK_TTL`, `PORT`, `MAX_RADIUS_KM`.
    > **Fait :** `PORT`, `MAX_CONCURRENT_JOBS`, `MAX_QUEUED_TASKS`, `JOB_TIMEOUT`, `TASK_TTL`, `MAX_RADIUS_KM` et `CORS_ORIGINS`, lues dans `backend/config.go`.

31. ✅ **Restes du backend Python** : `pyproject.toml` et `uv.lock` à la racine (FastAPI, httpx…) ne servent plus. Les déplacer dans `archive/` et ne garder qu'un `requirements` pour `utils/generate_colorbars.py` (qui a besoin de matplotlib et numpy, absents du pyproject).
    > **Fait :** `pyproject.toml` et `uv.lock` déplacés dans `archive/python-backend/`. `utils/requirements.txt` (matplotlib, numpy) est ajouté.

32. ✅ **Aucun test Go.** Tests unitaires à ajouter en priorité :
    - `applyDefaults` et `Validate` (aurait détecté #4) ;
    - `copernicusFilename` ;
    - `calculateRequiredTerrainTiles` ;
    - les handlers via `httptest`, avec un faux binaire `signalserver`.
    > **Fait :** `backend/main_test.go` couvre les défauts et la validation, `erpWatts`, `copernicusFilename`, `calculateRequiredTerrainTiles`, l'UUID, le TTL du store, les handlers via `httptest` (avec un faux `Predictor`), les fichiers statiques, CORS et les téléchargements DEM. Tests exécutés en CI avec `-race`.

33. ✅ **Cas limites de `calculateRequiredTerrainTiles`** (`splat.go:325`) :
    - près de l'antiméridien, elle produit des tuiles `W181` ou `E180` inexistantes (pas de bouclage de la longitude) ;
    - près des pôles, `cos(lat)` tend vers 0 et fait exploser le nombre de tuiles.
    > **Fait :** la longitude boucle (W180 au lieu de E180/W181), la latitude est bornée, et près d'un pôle (ou si l'emprise dépasse 180°) toutes les longitudes sont prises, ce qui donne au plus 360 tuiles par rangée.

34. ✅ `newUUID` ne positionne pas les bits de version et de variante, donc ce n'est pas un vrai UUIDv4. Utiliser `crypto/rand.Text()` (Go 1.24+) ou fixer les bits. Détail.
    > **Fait :** les bits de version (4) et de variante sont positionnés.

35. ✅ `demLocks` grossit indéfiniment (un mutex par tuile déjà demandée). `golang.org/x/sync/singleflight` ferait la même chose plus simplement. Détail.
    > **Fait :** remplacé par une map de téléchargements en cours, retirés une fois terminés. Pas de dépendance externe (`singleflight` aurait ajouté `golang.org/x/sync`).
