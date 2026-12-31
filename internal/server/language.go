package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/size"
	"github.com/davidsarkany/dfs/internal/store"
)

// texts holds everything the interface says. In pages, the script fills the places like %s.
var texts = map[string]struct{ en, hu string }{
	"sign-in":     {"Sign in", "Bejelentkezés"},
	"sign-out":    {"Sign out", "Kijelentkezés"},
	"signing-out": {"Signing out…", "Kijelentkezés folyamatban…"},
	"confirm-sign-out": {
		"An upload is running. Sign out anyway? It will stop. After signing in again, choose the same file to continue it.",
		"Egy feltöltés folyamatban van. Mégis kijelentkezik? A feltöltés leáll. Folytatásához újbóli bejelentkezés után válassza ki ugyanazt a fájlt.",
	},
	"sign-out-failed":   {"Signing out has failed", "A kijelentkezés nem sikerült"},
	"maybe-signed-in":   {"This browser may still be signed in.", "Lehet, hogy ez a böngésző még be van jelentkezve."},
	"to-start-page":     {"To the start page", "A kezdőlapra"},
	"sign-in-elsewhere": {"Sign in in another window", "Bejelentkezés másik ablakban"},
	"upload-stopped":    {"Stopped", "Leállítva"},
	"signed-in-as":      {"Signed in as", "Bejelentkezve:"},
	"username":          {"Username", "Felhasználónév"},
	"password":          {"Password", "Jelszó"},
	"wrong-sign-in":     {"Wrong username or password.", "Hibás felhasználónév vagy jelszó."},
	"wait-for-password": {
		"Too many wrong passwords. Please try again in %d min.",
		"Túl sok hibás jelszó. Kérjük, próbálja újra %d perc múlva.",
	},
	"user-disabled": {
		"This account is disabled. Please contact an Admin.",
		"Ez a fiók le van tiltva. Kérjük, forduljon egy adminisztrátorhoz.",
	},
	"too-many-sign-ins": {
		"Too many people are signing in at the moment. Please try again.",
		"Jelenleg túl sokan jelentkeznek be. Kérjük, próbálja újra.",
	},
	"change-password":  {"Change password", "Jelszó módosítása"},
	"current-password": {"Current password", "Jelenlegi jelszó"},
	"new-password":     {"New password", "Új jelszó"},
	"repeat-password":  {"New password again", "Új jelszó még egyszer"},
	"password-rule": {
		fmt.Sprintf("%d to %d characters.", password.MinLength, password.MaxLength),
		fmt.Sprintf("%d–%d karakter.", password.MinLength, password.MaxLength),
	},
	"signs-out-others": {
		"Changing the password signs you out on your other devices.",
		"A jelszó módosítása a többi eszközén kijelentkezteti.",
	},
	"wrong-password": {"The current password is wrong.", "A jelenlegi jelszó hibás."},
	"password-length": {
		fmt.Sprintf("The new password must have %d to %d characters.", password.MinLength, password.MaxLength),
		fmt.Sprintf("Az új jelszónak %d–%d karakterből kell állnia.", password.MinLength, password.MaxLength),
	},
	"passwords-differ": {"The two new passwords differ.", "A két új jelszó nem egyezik."},
	"password-changed": {
		"Password changed. Your other devices are signed out.",
		"A jelszó módosult. A többi eszközén kijelentkeztettük.",
	},
	"start-page":       {"Start page", "Kezdőlap"},
	"files":            {"Files", "Fájlok"},
	"file":             {"File", "Fájl"},
	"link":             {"Link", "Hivatkozás"},
	"copy":             {"Copy", "Másolás"},
	"copy-link":        {"Copy link", "Hivatkozás másolása"},
	"copy-direct-link": {"Copy Direct Link", "Közvetlen hivatkozás másolása"},
	"needs-javascript": {"This page needs JavaScript.", "Ehhez az oldalhoz JavaScript szükséges."},
	"needs-https": {
		"Uploading works only over HTTPS. This page was opened over plain HTTP, where browsers offer no way to check that files arrive intact.",
		"A feltöltés csak HTTPS-kapcsolaton működik. Ezt az oldalt titkosítatlan HTTP-n nyitotta meg, ahol a böngésző nem ad módot a fájlok épségének ellenőrzésére.",
	},
	"drop-files":   {"Drop files here", "Húzza ide a fájlokat"},
	"choose-files": {"Choose files", "Fájlok kiválasztása"},
	"file-rule": {
		"At most %s each. The upload starts at once. If an upload is interrupted, choose the same file again to continue it.",
		"Fájlonként legfeljebb %s. A feltöltés azonnal elindul. Ha egy feltöltés megszakad, a folytatásához válassza ki újra ugyanazt a fájlt.",
	},
	"choice":                  {"For new files:", "Az új fájlokra érvényes:"},
	"choice-expiry":           {"Expiry: %s", "Lejárat: %s"},
	"choice-no-expiry":        {"Expiry: never", "Lejárat: soha"},
	"choice-no-max-downloads": {"Downloads: no maximum", "Letöltések: nincs korlát"},
	"choice-password":         {"Download Password: yes", "Letöltési jelszó: van"},
	"choice-no-password":      {"Download Password: no", "Letöltési jelszó: nincs"},
	"choice-bad":              {"to be corrected", "javítandó"},
	"change":                  {"Change", "Módosítás"},
	"uploads":                 {"Uploads", "Feltöltések"},
	"uploading":               {"Uploading", "Feltöltés"},
	"upload-progress":         {"Progress of the upload: %s", "A feltöltés állása: %s"},
	"upload-waiting":          {"Waiting", "Várakozik"},
	"upload-done":             {"Uploaded", "Feltöltve"},
	"upload-continue":         {"Continue", "Folytatás"},
	"upload-retry-now":        {"Try now", "Próbálja most"},
	"upload-seconds":          {"%s s", "%s mp"},
	"upload-offline": {
		"The server cannot be reached. The upload continues by itself as soon as possible.",
		"A kiszolgáló nem érhető el. A feltöltés magától folytatódik, amint lehet.",
	},
	"upload-retrying": {"Trying again after an error:", "Újrapróbálkozás hiba után:"},
	"upload-failed":   {"The upload has stopped because of an error.", "A feltöltés hiba miatt leállt."},
	"upload-unreadable": {
		"The file cannot be read. If it has been changed, moved or deleted, please choose it again.",
		"A fájl nem olvasható. Ha módosult, vagy áthelyezték vagy törölték, kérjük, válassza ki újra.",
	},
	"unfinished": {"Unfinished uploads", "Befejezetlen feltöltések"},
	"arrived":    {"%s of %s has arrived.", "%s / %s érkezett meg."},
	"choose-again": {
		"Not complete. To continue it here, choose the same file again.",
		"Még nem teljes. Ha itt folytatná, válassza ki újra ugyanazt a fájlt.",
	},
	"removed-at":      {"If nothing more arrives, it will be removed:", "Ha nem érkezik több, a törlés időpontja:"},
	"discard":         {"Discard", "Elvetés"},
	"confirm-discard": {"Discard the upload of “%s”? What has arrived will be deleted.", "Elveti ennek a feltöltését: „%s”? Ami megérkezett belőle, törlődik."},
	"discarding":      {"Discarding", "Elvetés folyamatban"},
	"discarded":       {"Discarded", "Elvetve"},
	"discard-failed":  {"The upload could not be discarded. Please try again.", "A feltöltést nem sikerült elvetni. Kérjük, próbálja újra."},
	"discard-disk-full": {
		"The server's disk is full, so the upload could not be discarded. Some space has to be freed on the server in another way first.",
		"A kiszolgáló lemeze megtelt, ezért a feltöltést nem sikerült elvetni. Előbb más módon kell helyet felszabadítani a kiszolgálón.",
	},
	"discard-finished": {
		"The upload was completed before it could be discarded. It is now a File, which you can delete in the list.",
		"A feltöltés befejeződött, mielőtt elvethettük volna. Ebből már fájl lett, amelyet a listában törölhet.",
	},
	"upload-twice":   {"Already in the list of uploads:", "Már szerepel a feltöltések között:"},
	"upload-folders": {"Folders cannot be uploaded:", "Mappák nem tölthetők fel:"},
	"copy-all-links": {"Copy all links", "Összes hivatkozás másolása"},
	"space":          {"Your Files use %s. %s is free on the server.", "Az Ön fájljai %s helyet foglalnak. A kiszolgálón %s szabad."},
	"allowance-storage": {
		"You have used %s of your storage of %s. Of that, %s is for the full size of unfinished uploads.",
		"A tárhelyéből %s foglalt, összesen %s áll rendelkezésére. Ebből a befejezetlen feltöltések teljes mérete %s.",
	},
	"allowance-no-storage": {
		"You have used %s, with no limit. Of that, %s is for the full size of unfinished uploads.",
		"A tárhelyéből %s foglalt, korlát nincs. Ebből a befejezetlen feltöltések teljes mérete %s.",
	},
	"allowance-file-size": {"Largest File: %s.", "Legnagyobb fájl: %s."},
	"allowance-expiry":    {"Longest expiry, in days after the upload: %d.", "Leghosszabb lejárat, a feltöltés utáni napokban: %d."},
	"no-files":            {"You have no Files yet.", "Még nincsenek fájljai."},
	"space-of-user":       {"These Files use %s. %s is free on the server.", "Ezek a fájlok %s helyet foglalnak. A kiszolgálón %s szabad."},
	"no-files-of-user":    {"This User has no Files.", "Ennek a felhasználónak nincsenek fájljai."},
	"name":                {"Name", "Név"},
	"size":                {"Size", "Méret"},
	"uploaded-at":         {"Uploaded", "Feltöltve"},
	"downloads":           {"Downloads", "Letöltések"},
	"last-download":       {"Last Download", "Utolsó letöltés"},
	"sort-by":             {"Sort by", "Rendezés"},
	"time-left":           {"%s left", "még %s"},
	"moment-left":         {"Less than a minute left", "Kevesebb mint egy perc"},
	"never-expires":       {"Never", "Soha"},
	"protected":           {"Password", "Jelszóval védett"},
	"content-missing":     {"Content missing", "Hiányzó tartalom"},
	"content-missing-why": {
		"The content of this File is not on the server, for example after a restore. Until it is back, its links show “Not available” to everybody. If the content is put back, its links work as before, with its File Limits and its Download Password. You can also delete it.",
		"Ennek a fájlnak a tartalma nincs a kiszolgálón, például egy visszaállítás miatt. Amíg nem kerül vissza, a hivatkozásai mindenkinek azt mutatják: „Nem elérhető”. Ha a tartalom visszakerül, a hivatkozásai ugyanúgy működnek, mint előtte, a fájlkorlátaival és a letöltési jelszavával együtt. Törölheti is.",
	},
	"settings":  {"Settings", "Beállítások"},
	"links":     {"Links", "Hivatkozások"},
	"link-rule": {"Leads to the Download Page.", "A letöltőoldalra vezet."},
	"direct-link-rule": {
		"Returns the File at once, for example for curl or a download manager.",
		"Azonnal a fájlt adja, például a curl vagy egy letöltésvezérlő számára.",
	},
	"close":                   {"Close", "Bezárás"},
	"cancel":                  {"Cancel", "Mégse"},
	"save":                    {"Save changes", "Módosítások mentése"},
	"saving":                  {"Saving…", "Mentés folyamatban…"},
	"deleting":                {"Deleting…", "Törlés folyamatban…"},
	"settings-saved":          {"The changes have been saved.", "A módosítások mentve."},
	"nothing-changed":         {"This attempt has changed nothing.", "Ez a próbálkozás semmit sem módosított."},
	"password-saved":          {"The Download Password has been saved.", "A letöltési jelszót mentettük."},
	"password-removed":        {"The Download Password has been removed.", "A letöltési jelszót eltávolítottuk."},
	"password-saving-unknown": {"It is not certain whether the Download Password has been changed.", "Nem biztos, hogy a letöltési jelszó módosult."},
	"limits-not-saved":        {"The File Limits have not been changed.", "A fájlkorlátok nem módosultak."},
	"limits-saving-unknown":   {"It is not certain whether the File Limits have been changed.", "Nem biztos, hogy a fájlkorlátok módosultak."},
	"confirm-close": {
		"Close without saving? What you have changed or entered here will be lost.",
		"Bezárja mentés nélkül? Amit itt módosított vagy beírt, elvész.",
	},
	"go-on-editing": {"Go on editing", "Szerkesztés folytatása"},
	"close-unsaved": {"Close without saving", "Bezárás mentés nélkül"},
	"file-gone": {
		"This File is no longer available. It may have been deleted meanwhile.",
		"Ez a fájl már nem elérhető. Lehet, hogy közben törölték.",
	},

	"expires":           {"Expires", "Lejár"},
	"at-most-downloads": {"Downloads: at most %d", "Letöltések: legfeljebb %d"},
	"expired":           {"Expired", "Lejárt"},
	"removed-after":     {"Removed for good after", "Végleges törlés ezután"},
	"expiry":            {"Expiry", "Lejárat"},
	"keep-expiry":       {"Keep", "Marad"},
	"no-expiry":         {"Never", "Soha"},
	"new-expiry":        {"In a number of days from now", "Mostantól számított napok múlva"},
	"expiry-days":       {"Days until expiry", "Napok száma a lejáratig"},
	"expiry-days-rule":  {"Whole days of 24 hours, from now.", "Egész, 24 órás napok, mostantól számítva."},
	"max-downloads":     {"Maximum number of Downloads", "Letöltések legnagyobb száma"},
	"max-downloads-rule": {
		"Empty: no maximum. The Downloads so far count too: %d.",
		"Üresen nincs korlát. Az eddigi letöltések is számítanak: %d.",
	},
	"limits-optional": {"Optional.", "Nem kötelező."},
	"limits-rule": {
		"They apply to all files that you choose next, and can be changed later for each File. A day has 24 hours, counted from the end of the upload.",
		"Az ezután kiválasztott összes fájlra érvényes, később fájlonként módosítható. Egy nap 24 óra, a feltöltés végétől számítva.",
	},
	"without-password": {"Upload without password", "Feltöltés jelszó nélkül"},
	"start-waiting":    {"Upload the waiting files", "Várakozó fájlok feltöltése"},
	"files-wait": {
		"These files wait until you start them:",
		"Ezek a fájlok addig várnak, amíg Ön el nem indítja őket:",
	},
	"password-missing": {
		"A Download Password was entered while the files waited, and now the field is empty. Enter one, or choose “Upload without password”.",
		"A fájlok várakozása közben volt megadva letöltési jelszó, de a mező most üres. Adjon meg egyet, vagy válassza ezt: „Feltöltés jelszó nélkül”.",
	},
	"same-file-waits": {
		"The same file waits above until you start it.",
		"Ugyanez a fájl fent várakozik, amíg Ön el nem indítja.",
	},
	"bad-expiry-days": {
		"The number of days must be a whole number from 1 to %d.",
		"A napok száma csak 1 és %d közötti egész szám lehet.",
	},
	"expiry-too-long": {
		"Your Files must expire, at most %d days after the upload. Please enter a number of days up to that.",
		"Az Ön fájljainak le kell járniuk, legfeljebb a feltöltés után %d nappal. Kérjük, legfeljebb ennyi napot adjon meg.",
	},
	"expiry-needed-rule": {
		"Your User Limits require an expiry of at most %d days.",
		"Az Ön felhasználói korlátai miatt a lejárat megadása kötelező, legfeljebb %d nap.",
	},
	"longest-expiry": {"The longest that you can choose", "A leghosszabb, amit választhat"},
	"longest-expiry-rule": {
		"Because of your User Limits, you cannot choose a later time. Only an Admin can extend it further.",
		"Az Ön felhasználói korlátai miatt ennél későbbi időpontot nem választhat. Ennél tovább csak egy adminisztrátor hosszabbíthatja meg.",
	},
	"expiry-days-at-most": {"At most %d.", "Legfeljebb %d."},
	"expiry-too-late": {
		"Your User Limits do not allow this expiry. This File can expire at %s at the latest.",
		"Az Ön felhasználói korlátai ezt a lejáratot nem engedik. Ez a fájl legkésőbb ekkor járhat le: %s.",
	},
	"expiry-over": {
		"The latest expiry that your User Limits allow for this File has passed: %s. You can only keep the expiry as it is. Only an Admin can extend it.",
		"Az a legkésőbbi lejárat, amelyet az Ön felhasználói korlátai ennél a fájlnál engednek, már elmúlt: %s. A lejáratot csak változatlanul hagyhatja. Meghosszabbítani csak egy adminisztrátor tudja.",
	},
	"longest-expiry-changed": {
		"The longest expiry that you can choose is another one now: %s. The File Limits have not been changed. If you want this time, save again.",
		"A leghosszabb választható lejárat már más: %s. A fájlkorlátok nem módosultak. Ha ezt az időpontot szeretné, mentse újra.",
	},
	"no-longest-expiry": {
		"Your User Limits have changed, and nothing limits the expiry any more. Please choose again.",
		"Az Ön felhasználói korlátai megváltoztak, és a lejáratot már semmi sem korlátozza. Kérjük, válasszon újra.",
	},
	"days-not-chosen": {
		"You have entered a number of days, but chosen something else as the expiry. Please choose the days, or clear them.",
		"Megadta a napok számát, de a lejáratnál mást választott. Kérjük, válassza a napokat, vagy törölje a számot.",
	},
	"bad-max-downloads": {
		fmt.Sprintf("The maximum number of Downloads must be a whole number from 1 to %d, or empty.", store.MaxMaxDownloads),
		fmt.Sprintf("A letöltések legnagyobb száma csak 1 és %d közötti egész szám lehet, vagy üres.", store.MaxMaxDownloads),
	},
	"limits-disk-full": {
		"The server's disk is full, so the File Limits could not be changed. Some space has to be freed on the server first.",
		"A kiszolgáló lemeze megtelt, ezért a fájlkorlátokat nem sikerült módosítani. Előbb helyet kell felszabadítani a kiszolgálón.",
	},
	"download-password":        {"Download Password", "Letöltési jelszó"},
	"new-download-password":    {"New Download Password", "Új letöltési jelszó"},
	"remove-download-password": {"Remove Download Password", "Letöltési jelszó eltávolítása"},
	"has-download-password":    {"Protected by a Download Password.", "Letöltési jelszó védi."},
	"no-download-password":     {"There is no Download Password.", "Nincs letöltési jelszó."},
	"generate":                 {"Generate password", "Jelszó előállítása"},
	"copy-password":            {"Copy password", "Jelszó másolása"},
	"download-password-rule": {
		"%d to 128 characters. It does not encrypt the File. It cannot be read again later, only replaced or removed, so copy it now.",
		"%d–128 karakter. Nem titkosítja a fájlt. Később nem olvasható el újra, csak lecserélhető vagy eltávolítható, ezért másolja ki most.",
	},
	"download-password-upload-rule": {
		"Optional. If an unfinished upload is continued while the field is empty, the earlier password stays.",
		"Nem kötelező. Ha egy befejezetlen feltöltést üres mezővel folytat, a korábbi jelszó marad.",
	},
	"download-password-change-rule": {
		"A new password applies at once. Downloads that are running can finish, but to resume one, the new password is necessary.",
		"Az új jelszó azonnal érvényes. A már futó letöltések befejeződhetnek, de a folytatásukhoz az új jelszó szükséges.",
	},
	"download-password-length": {
		"The Download Password must have %d to 128 characters.",
		"A letöltési jelszónak %d–128 karakterből kell állnia.",
	},
	"download-password-disk-full": {
		"The server's disk is full, so the Download Password could not be changed. Some space has to be freed on the server first.",
		"A kiszolgáló lemeze megtelt, ezért a letöltési jelszót nem sikerült módosítani. Előbb helyet kell felszabadítani a kiszolgálón.",
	},
	"remove-password-rule": {
		"After that, everybody who has a link can download the File, unless it has expired.",
		"Ezután bárki letöltheti a fájlt, akinek van hivatkozása hozzá, kivéve, ha lejárt.",
	},
	"download-password-needed": {"Please enter the Download Password.", "Kérjük, adja meg a letöltési jelszót."},
	"wrong-download-password":  {"Wrong Download Password.", "Hibás letöltési jelszó."},
	"too-many-passwords": {
		"Too many passwords are being checked at the moment. Please try again.",
		"Jelenleg túl sok jelszó ellenőrzése folyik. Kérjük, próbálja újra.",
	},
	"actions":         {"Actions", "Műveletek"},
	"delete":          {"Delete", "Törlés"},
	"delete-file":     {"Delete File", "Fájl törlése"},
	"delete-for-good": {"Delete for good", "Végleges törlés"},
	"file-deleted":    {"The File has been deleted.", "A fájl törölve."},
	"confirm-delete":  {"Delete “%s” for good? Its links will stop working.", "Végleg törli ezt: „%s”? A hivatkozásai nem fognak működni."},
	"download":        {"Download", "Letöltés"},

	"bad-name":  {"This filename cannot be used.", "Ez a fájlnév nem használható."},
	"too-large": {"The file is too large. At most %s is allowed.", "A fájl túl nagy. Legfeljebb %s engedélyezett."},
	"too-large-for-user": {
		"The file is too large. Your User Limits allow at most %s for a file.",
		"A fájl túl nagy. Az Ön felhasználói korlátai fájlonként legfeljebb %s méretet engednek.",
	},
	"no-storage": {
		"There is not enough room for this file in your storage: %s is left. Delete Files or discard unfinished uploads. Then you can continue.",
		"Ehhez a fájlhoz nincs elég hely az Ön tárhelyén: %s maradt. Töröljön fájlokat, vagy vessen el befejezetlen feltöltéseket. Ezután folytathatja.",
	},
	"length-required": {
		"The size of the file must be known before the upload starts. Please send it in the header Content-Length.",
		"A fájl méretének már a feltöltés kezdete előtt ismertnek kell lennie. Kérjük, küldje el a Content-Length fejlécben.",
	},
	"bad-parameter": {
		"The parameter “%s” does not exist here, or it was given more than once.",
		"Itt nincs „%s” nevű paraméter, vagy többször is szerepel.",
	},
	"bad-sha256": {
		"The SHA-256 must have 64 hexadecimal digits.",
		"Az SHA-256 értéknek 64 hexadecimális számjegyből kell állnia.",
	},
	"wrong-sha256": {
		"What has arrived does not have the SHA-256 that you have given. Nothing of it was kept. Please upload the file again.",
		"A megérkezett tartalom SHA-256 értéke nem egyezik a megadottal. Semmit sem őriztünk meg belőle. Kérjük, töltse fel újra a fájlt.",
	},
	"bad-password-header": {
		"The Download Password must be given only once, and written in UTF-8.",
		"A letöltési jelszót csak egyszer, UTF-8 kódolással lehet megadni.",
	},
	"upload-incomplete": {
		"The file has not arrived completely. Nothing of it was kept. Please upload it again.",
		"A fájl nem érkezett meg teljesen. Semmit sem őriztünk meg belőle. Kérjük, töltse fel újra.",
	},
	"upload-paused": {
		"No data has arrived for too long, so the upload was ended. Nothing of the file was kept. Please upload it again.",
		"Túl sokáig nem érkezett adat, ezért a feltöltés véget ért. A fájlból semmit sem őriztünk meg. Kérjük, töltse fel újra.",
	},
	"upload-disk-full": {
		"The server's disk is full. Nothing of the file was kept. Once there is free space again, please upload it again.",
		"A kiszolgáló lemeze megtelt. A fájlból semmit sem őriztünk meg. Ha újra lesz szabad hely, kérjük, töltse fel újra.",
	},

	"api-keys": {"API Keys", "API-kulcsok"},
	"api-keys-rule": {
		"With an API Key, a script can upload and manage your own Files, and nothing else. It is valid until you revoke it, also after you change your password.",
		"Egy API-kulccsal egy szkript az Ön saját fájljait töltheti fel és kezelheti, semmi mást. A kulcs addig érvényes, amíg Ön vissza nem vonja, a jelszava módosítása után is.",
	},
	"no-keys": {"You have no API Keys.", "Nincsenek API-kulcsai."},
	"new-key": {"New API Key", "Új API-kulcs"},
	"key-name-rule": {
		fmt.Sprintf("For example, what the key is for. At most %d characters.", store.MaxKeyNameLength),
		fmt.Sprintf("Például az, hogy mire való a kulcs. Legfeljebb %d karakter.", store.MaxKeyNameLength),
	},
	"create-key": {"Create API Key", "API-kulcs létrehozása"},
	"key-created": {
		"The API Key has been created. Copy it now: it cannot be seen again.",
		"Az API-kulcs létrejött. Másolja ki most: később nem tekinthető meg újra.",
	},
	"your-new-key": {"Your new API Key", "Az Ön új API-kulcsa"},
	"copy-key":     {"Copy API Key", "API-kulcs másolása"},
	"created-at":   {"Created", "Létrehozva"},
	"last-used":    {"Last used", "Utolsó használat"},
	"never-used":   {"Never", "Még soha"},
	"revoke":       {"Revoke", "Visszavonás"},
	"key-revoked":  {"The API Key has been revoked.", "Az API-kulcs visszavonva."},
	"confirm-revoke": {
		"Revoke “%s” for good? Scripts that use this API Key will stop working, and their running uploads are cut.",
		"Végleg visszavonja ezt: „%s”? Az ezt az API-kulcsot használó szkriptek nem fognak működni, és a futó feltöltéseik megszakadnak.",
	},
	"bad-key-name": {
		fmt.Sprintf("The name of an API Key must have 1 to %d characters.", store.MaxKeyNameLength),
		fmt.Sprintf("Az API-kulcs nevének 1–%d karakterből kell állnia.", store.MaxKeyNameLength),
	},
	"too-many-keys": {
		fmt.Sprintf("You already have %d API Keys, and more are not possible. Please revoke one that you do not need any more.", store.MaxKeys),
		fmt.Sprintf("Már %d API-kulcsa van, több nem lehet. Kérjük, vonjon vissza egyet, amelyre már nincs szüksége.", store.MaxKeys),
	},
	"keys-disk-full": {
		"The server's disk is full, so the API Keys could not be changed. Some space has to be freed on the server first.",
		"A kiszolgáló lemeze megtelt, ezért az API-kulcsokat nem sikerült módosítani. Előbb helyet kell felszabadítani a kiszolgálón.",
	},
	"wrong-key":    {"This API Key is wrong or has been revoked.", "Ez az API-kulcs hibás, vagy visszavonták."},
	"not-with-key": {"This is not possible with an API Key, only after signing in in a browser.", "Ez API-kulccsal nem lehetséges, csak böngészőben, bejelentkezés után."},

	"signed-out": {"You are signed out. Please sign in again.", "Ön kijelentkezett. Kérjük, jelentkezzen be újra."},
	"other-user": {
		"Somebody else has signed in meanwhile. Please reload the page.",
		"Közben valaki más jelentkezett be. Kérjük, töltse újra az oldalt.",
	},
	"no-upload": {
		"This upload no longer exists. It may have been discarded in another window. If you still need it, please start again.",
		"Ez a feltöltés már nem létezik. Lehet, hogy egy másik ablakban elvetették. Ha még szüksége van rá, kérjük, kezdje újra.",
	},
	"no-protected-upload": {
		"This upload no longer exists with its Download Password. It may have been discarded in another window. If you still need it, choose the file again and enter a password. If you leave the field empty, the File will not be protected.",
		"Ez a feltöltés a letöltési jelszavával együtt már nem létezik. Lehet, hogy egy másik ablakban elvetették. Ha még szüksége van rá, válassza ki újra a fájlt, és adjon meg jelszót. Ha a mezőt üresen hagyja, a fájlt nem fogja jelszó védeni.",
	},
	"no-space": {
		"There is not enough free space on the server for this file. At most %s is available.",
		"Nincs elég szabad hely a kiszolgálón ehhez a fájlhoz. Legfeljebb %s áll rendelkezésre.",
	},
	"disk-full": {
		"The server's disk is full. What has arrived is kept. Once there is free space again, the upload can continue.",
		"A kiszolgáló lemeze megtelt. Ami megérkezett, megmarad. Ha újra lesz szabad hely, a feltöltés folytatható.",
	},
	"taken-over":       {"This upload is being continued in another window.", "Ezt a feltöltést egy másik ablakban folytatják."},
	"chunk-corrupt":    {"This part of the file was damaged on the way.", "A fájlnak ez a része útközben megsérült."},
	"superseded":       {"A newer request has continued this upload.", "Egy újabb kérés folytatta ezt a feltöltést."},
	"wrong-offset":     {"This is not the next part of the file.", "Nem a fájl következő része érkezett."},
	"chunk-too-large":  {"This part of the file is too large.", "A fájlnak ez a része túl nagy."},
	"chunk-incomplete": {"This part of the file has not arrived completely.", "A fájlnak ez a része nem érkezett meg teljesen."},

	"untrusted-proxy": {
		"The addresses of visitors are not known. The proxy at %[1]s passes them on, but it is not trusted, so all visitors count as one address and can lock each other out. If this is your proxy, add %[1]s to DFS_TRUSTED_PROXIES. The README says more.",
		"A látogatók címe nem ismert. A(z) %[1]s címen lévő proxy továbbítja őket, de nem megbízható, ezért minden látogató egy címnek számít, és kizárhatják egymást. Ha ez az Ön proxyja, vegye fel ezt a DFS_TRUSTED_PROXIES beállításba: %[1]s. Bővebben a README-ben.",
	},
	"untrusted-source": {
		"The addresses of visitors are not known. A proxy that is not trusted passes them on, so all visitors behind it count as one address and can lock each other out. If this is your proxy, add its address to DFS_TRUSTED_PROXIES. The README says more.",
		"A látogatók címe nem ismert. Egy nem megbízható proxy továbbítja őket, ezért a mögötte lévő látogatók egy címnek számítanak, és kizárhatják egymást. Ha ez az Ön proxyja, vegye fel a címét a DFS_TRUSTED_PROXIES beállításba. Bővebben a README-ben.",
	},

	"users":           {"Users", "Felhasználók"},
	"user":            {"User", "Felhasználó"},
	"admin":           {"Admin", "Adminisztrátor"},
	"owner":           {"Owner", "Tulajdonos"},
	"role":            {"Role", "Szerepkör"},
	"state":           {"State", "Állapot"},
	"active":          {"Active", "Aktív"},
	"disabled":        {"Disabled", "Letiltva"},
	"new-user":        {"New User", "Új felhasználó"},
	"username-rule":   {"1 to 64 characters: English letters, digits, “.”, “_”, “-” and “@”. It cannot be changed later.", "1–64 karakter: angol betűk, számjegyek, „.”, „_”, „-” és „@”. Később nem módosítható."},
	"bad-username":    {"This username cannot be used. It must have 1 to 64 characters: English letters, digits, “.”, “_”, “-” and “@”.", "Ez a felhasználónév nem használható. 1–64 karakterből kell állnia: angol betűk, számjegyek, „.”, „_”, „-” és „@”."},
	"username-taken":  {"There already is a User with this username.", "Ilyen nevű felhasználó már létezik."},
	"create-as-admin": {"Admin: can manage every File and every User", "Adminisztrátor: minden fájlt és minden felhasználót kezelhet"},
	"create-user":     {"Create User", "Felhasználó létrehozása"},
	"user-created":    {"The User has been created.", "A felhasználó létrejött."},
	"user-password-rule": {
		fmt.Sprintf("%d to %d characters. It cannot be read again later, only replaced, so copy it now and give it to the User.", password.MinLength, password.MaxLength),
		fmt.Sprintf("%d–%d karakter. Később nem olvasható el újra, csak lecserélhető, ezért másolja ki most, és adja át a felhasználónak.", password.MinLength, password.MaxLength),
	},
	"set-user-password": {"Set new password", "Új jelszó beállítása"},
	"user-password-effect": {
		"A new password signs the User out on all devices. It does not enable a Disabled User.",
		"Az új jelszó a felhasználót minden eszközén kijelentkezteti. Letiltott felhasználót nem engedélyez.",
	},
	"user-password-set": {"The new password is set. The User is signed out on all devices.", "Az új jelszó beállítva. A felhasználót minden eszközén kijelentkeztettük."},
	"disable-user":      {"Disable User", "Felhasználó letiltása"},
	"disable-user-rule": {
		"The User is signed out at once and cannot sign in, and running uploads are cut. They can go on if the User is enabled again before they are removed. The links of the Files keep working.",
		"A felhasználót azonnal kijelentkeztetjük, és nem tud bejelentkezni, a futó feltöltései megszakadnak. Ezek folytathatók, ha a felhasználót a törlésük előtt újra engedélyezik. A fájlok hivatkozásai tovább működnek.",
	},
	"user-is-disabled": {"The User is disabled.", "A felhasználó letiltva."},
	"enable-user":      {"Enable User", "Felhasználó engedélyezése"},
	"enable-user-rule": {
		"The User can sign in again, with their current password.",
		"A felhasználó újra bejelentkezhet a jelenlegi jelszavával.",
	},
	"user-is-enabled":  {"The User is enabled.", "A felhasználó engedélyezve."},
	"make-admin":       {"Make an Admin", "Adminisztrátorrá tétel"},
	"make-admin-rule":  {"An Admin can manage every File and every User. The User Limits are kept, but do not apply as long as they are an Admin.", "Az adminisztrátor minden fájlt és minden felhasználót kezelhet. A felhasználói korlátok megmaradnak, de nem érvényesek, amíg adminisztrátor."},
	"user-is-admin":    {"The User is an Admin now.", "A felhasználó mostantól adminisztrátor."},
	"make-user":        {"Make an ordinary User", "Egyszerű felhasználóvá tétel"},
	"make-user-rule":   {"An ordinary User can manage only their own Files. The User Limits apply to them again at once. That deletes nothing.", "Az egyszerű felhasználó csak a saját fájljait kezelheti. A felhasználói korlátok azonnal újra érvényesek rá. Emiatt semmi sem törlődik."},
	"user-is-no-admin": {"The User is no longer an Admin.", "A felhasználó már nem adminisztrátor."},
	"delete-user":      {"Delete User", "Felhasználó törlése"},
	"delete-user-rule": {
		"The User is deleted for good, with these Files and unfinished uploads. The links of the Files will stop working, and running transfers are cut at once.",
		"A felhasználó véglegesen törlődik, ezekkel a fájlokkal és befejezetlen feltöltésekkel együtt. A fájlok hivatkozásai nem fognak működni, és a futó átvitelek azonnal megszakadnak.",
	},
	"delete-user-files": {"Delete User and Files", "Felhasználó és fájlok törlése"},
	"delete-user-files-changed": {
		"The number of Files has changed meanwhile, so nothing has been deleted. Please check it again.",
		"A fájlok száma közben megváltozott, ezért semmit sem töröltünk. Kérjük, ellenőrizze újra.",
	},
	"user-deleted": {"The User has been deleted.", "A felhasználó törölve."},
	"not-oneself": {
		"You cannot disable or delete yourself, or give up being an Admin. Another Admin has to do that, so that there always is one. Your own User Limits are for another Admin to set too. You change your own password on the page “Change password”.",
		"Saját magát nem tilthatja le és nem törölheti, és a saját adminisztrátori szerepkörét sem veheti el. Ezt egy másik adminisztrátornak kell megtennie, hogy mindig maradjon legalább egy. A saját felhasználói korlátait is csak egy másik adminisztrátor állíthatja be. A saját jelszavát a „Jelszó módosítása” oldalon változtathatja meg.",
	},
	"storage":            {"Storage", "Tárhely"},
	"used-of":            {"%s of %s", "%s / %s"},
	"user-limits":        {"User Limits", "Felhasználói korlátok"},
	"change-user-limits": {"Change User Limits", "Felhasználói korlátok módosítása"},
	"user-limits-set":    {"The User Limits are set.", "A felhasználói korlátok beállítva."},
	"user-limits-of-admin": {
		"As long as this User is an Admin, the User Limits are kept but do not apply.",
		"Amíg ez a felhasználó adminisztrátor, a felhasználói korlátok megmaradnak, de nem érvényesek.",
	},
	"user-limits-rule": {
		"This deletes nothing, and unfinished uploads can go on. Existing Files are affected only when the User changes their expiry. The expiry of an unfinished upload is shortened at its end if necessary.",
		"Ettől semmi sem törlődik, és a befejezetlen feltöltések folytathatók. A meglévő fájlokra csak akkor hat, ha a felhasználó módosítja a lejáratukat. A befejezetlen feltöltések lejárata szükség esetén a feltöltés végén rövidül meg.",
	},
	"no-user-limit": {"no limit", "nincs korlát"},
	"max-storage":   {"Total storage", "Teljes tárhely"},
	"max-storage-rule": {
		"A whole number with a unit, for example 20GB or 1536MB. The units are B, KB, MB, GB and TB, powers of 1024. All Files count, also Expired Files, and the full size of unfinished uploads. Empty: no limit.",
		"Egész szám mértékegységgel, például 20GB vagy 1536MB. A mértékegységek: B, KB, MB, GB és TB, 1024 hatványai. Minden fájl számít, a lejártak is, valamint a befejezetlen feltöltések teljes mérete. Üresen nincs korlát.",
	},
	"max-file-size": {"Largest File", "Legnagyobb fájl"},
	"max-file-size-rule": {
		"Written in the same way. At most %s, the maximum of the server, which applies in any case. Empty: only that one applies.",
		"Ugyanígy írandó. Legfeljebb %s, a kiszolgáló maximuma, amely mindenképpen érvényes. Üresen csak az érvényes.",
	},
	"max-file-size-above": {"the maximum of the server is lower: %s", "a kiszolgáló maximuma kisebb: %s"},
	"max-expiry-days":     {"Longest expiry, in days", "Leghosszabb lejárat, napokban"},
	"max-expiry-days-rule": {
		fmt.Sprintf("Whole days of 24 hours from the end of the upload, from 1 to %d. The Files of the User then cannot be kept for good. Empty: no limit.", store.MaxExpiryDays),
		fmt.Sprintf("Egész, 24 órás napok a feltöltés végétől, 1 és %d között. A felhasználó fájljai ekkor nem maradhatnak meg korlátlan ideig. Üresen nincs korlát.", store.MaxExpiryDays),
	},
	"bad-max-storage": {
		"The total storage must be a whole number with a unit, for example 20GB, and at most %s, or empty.",
		"A teljes tárhely csak mértékegységgel írt egész szám lehet, például 20GB, legfeljebb %s, vagy üres.",
	},
	"bad-max-file-size": {
		"The largest File must be a whole number with a unit, for example 500MB, and at most %s, the maximum of the server, or empty.",
		"A legnagyobb fájl csak mértékegységgel írt egész szám lehet, például 500MB, legfeljebb %s, a kiszolgáló maximuma, vagy üres.",
	},
	"bad-max-expiry-days": {
		fmt.Sprintf("The longest expiry must be a whole number of days from 1 to %d, or empty.", store.MaxExpiryDays),
		fmt.Sprintf("A leghosszabb lejárat csak 1 és %d közötti egész számú nap lehet, vagy üres.", store.MaxExpiryDays),
	},
	"user-disk-full": {
		"The server's disk is full, so nothing has been changed. Some space has to be freed on the server in another way first.",
		"A kiszolgáló lemeze megtelt, ezért semmi sem módosult. Előbb más módon kell helyet felszabadítani a kiszolgálón.",
	},

	"not-available":     {"Not available", "Nem elérhető"},
	"not-available-why": {"This page does not exist or is no longer available.", "Ez az oldal nem létezik, vagy már nem elérhető."},
	"wait":              {"Please wait", "Kérjük, várjon"},
	"wait-for-links": {
		"Too many requests for links that do not exist have come from your address. Please try again in %d min.",
		"Túl sok kérés érkezett az Ön címéről nem létező hivatkozásokra. Kérjük, próbálja újra %d perc múlva.",
	},
	"loading":        {"Loading…", "Betöltés…"},
	"try-again":      {"Try again", "Próbálja újra"},
	"unreachable":    {"The server cannot be reached. Please try again.", "A kiszolgáló nem érhető el. Kérjük, próbálja újra."},
	"refused":        {"Request refused", "Elutasított kérés"},
	"cross-site-why": {"The request came from another site, so it was not carried out.", "A kérés egy másik webhelyről érkezett, ezért nem hajtottuk végre."},
	"bad-form-why":   {"The submitted form could not be read.", "A beküldött űrlapot nem sikerült feldolgozni."},
	"bad-request-why": {
		"The request could not be read completely. Please try again.",
		"A kérést nem sikerült teljesen beolvasni. Kérjük, próbálja újra.",
	},
	"error":     {"Something went wrong", "Hiba történt"},
	"error-why": {"Please try again later.", "Kérjük, próbálja újra később."},
	"delete-disk-full": {
		"The server's disk is full, so the File could not be deleted. Some space has to be freed on the server in another way first.",
		"A kiszolgáló lemeze megtelt, ezért a fájlt nem sikerült törölni. Előbb más módon kell helyet felszabadítani a kiszolgálón.",
	},
}

// text returns what the interface says for a key, with args filled in.
func text(lang, key string, args ...any) string {
	t, ok := texts[key]
	if !ok {
		panic("no text for " + key)
	}
	format := t.en
	if lang == "hu" {
		format = t.hu
	}
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// formatSize writes a size in units of 1024.
func formatSize(lang string, bytes int64) string {
	text := size.Rounded(bytes)
	if lang == "hu" {
		text = strings.Replace(text, ".", ",", 1)
	}
	return text
}

// language picks Hungarian if the browser prefers it to English, else English.
func language(r *http.Request) string {
	best, bestQuality := "en", 0.0
	for _, entry := range strings.Split(strings.Join(r.Header.Values("Accept-Language"), ","), ",") {
		tag, params, _ := strings.Cut(entry, ";")
		primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if primary != "hu" && primary != "en" {
			continue
		}
		quality := 1.0
		if q, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			var err error
			if quality, err = strconv.ParseFloat(q, 64); err != nil {
				continue
			}
		}
		if quality > bestQuality {
			best, bestQuality = primary, quality
		}
	}
	return best
}
