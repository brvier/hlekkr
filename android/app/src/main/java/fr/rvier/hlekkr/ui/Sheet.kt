package fr.rvier.hlekkr.ui

import android.content.pm.PackageManager
import android.os.Environment
import android.view.WindowManager
import androidx.activity.compose.BackHandler
import androidx.activity.compose.LocalActivity
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale

// The recovery sheet (SPEC.md §14): made to be printed, and read back to
// restore. Its text opens the folders: it stays in memory, never in what
// Android saves, and out of screenshots.

/** A sheet as the core made it; [folders] and [nodes] are names. [unreceived]: none of the nodes was there to hear of it. */
class Sheet(
    val text: String, val qr: JSONArray?, val folders: List<String>, val nodes: List<String>, val unreceived: Boolean, created: String,
) {
    val created: String = OffsetDateTime.parse(created).atZoneSameInstant(ZoneId.systemDefault())
        .format(DateTimeFormatter.ofPattern("d MMMM yyyy, HH:mm", Locale.FRENCH))

    /**
     * The text in lines of [perLine] groups of six characters, as the command
     * line prints it. The rule below tells the core where it ends, in a copy
     * of the whole page too.
     */
    fun lines(perLine: Int): List<String> =
        listOf(text.substringBefore(':') + ":") +
            text.substringAfter(':').chunked(6).chunked(perLine).map { it.joinToString(" ") } + "-".repeat(7 * perLine - 1)
}

/** The names of the folders of this device, by ID. */
private suspend fun folderNames(core: Core): Map<String, String> =
    JSONArray(core.api("GET", "/folders")).objects().associate { it.optString("id") to folderTitle(it) }

/** Neither a screenshot nor a picture among the recent apps while this is on the screen. */
@Composable
private fun NoCapture() {
    val window = LocalActivity.current?.window
    DisposableEffect(window) {
        window?.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        onDispose { window?.clearFlags(WindowManager.LayoutParams.FLAG_SECURE) }
    }
}

@Composable
fun RecoverySheetScreen(core: Core, screen: Screen, nav: Nav) {
    val activity = LocalActivity.current
    val chrome = LocalChrome.current
    var sheet by screen.hold { mutableStateOf<Sheet?>(null) }
    // Once made, a sheet counts as printed everywhere: leaving it unprinted
    // by mistake, or before it is there, would go unnoticed until the day it
    // is needed.
    var leaving by rememberSaveable { mutableStateOf(false) }
    val leave: () -> Unit = { if (sheet == null && !screen.busy) nav.leave(screen) else leaving = true }
    BackHandler(onBack = leave)
    NoCapture()
    Page(stringResource(R.string.sheet_title), onBack = leave) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(stringResource(R.string.sheet_text), style = MaterialTheme.typography.bodyLarge)
            Group { Item(stringResource(R.string.sheet_warning_title), stringResource(R.string.sheet_warning),
                icon = { Badge(Glyphs.Lock, Tone.ATTENTION) }) }
            val s = sheet
            if (s == null) {
                ErrorText(screen.error)
                Button(enabled = !screen.busy, modifier = Modifier.fillMaxWidth(), onClick = {
                    chrome.submit(then = { sheet = it }, late = chrome.text(R.string.sheet_lost)) {
                        val folders = folderNames(core)
                        val devices = JSONArray(core.api("GET", "/devices")).objects().associate { it.optString("id") to deviceName(it) }
                        val made = JSONObject(core.api("POST", "/recovery-sheet"))
                        Sheet(
                            made.getString("text"), made.optJSONObject("qr")?.optJSONArray("rows"),
                            made.optJSONArray("folders").strings().map { folders[it] ?: it },
                            made.optJSONArray("nodes").strings().map { devices[it] ?: it.take(7) },
                            made.optJSONArray("connected")?.length() == 0,
                            made.getString("created"),
                        )
                    }
                }) { Text(stringResource(R.string.sheet_create)) }
                return@Column
            }
            if (activity?.packageManager?.hasSystemFeature(PackageManager.FEATURE_PRINTING) == true) {
                Button(onClick = { printSheet(activity, s) }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.sheet_print)) }
            }
            Text(stringResource(R.string.sheet_check), style = MaterialTheme.typography.bodyMedium, color = Tone.ATTENTION.color())
            if (s.unreceived) {
                Text(stringResource(R.string.sheet_unreceived), style = MaterialTheme.typography.bodyMedium, color = Tone.ATTENTION.color())
            }
            s.qr?.let { QrCode(it, stringResource(R.string.sheet_title), Modifier.fillMaxWidth()) }
            Text(s.lines(4).joinToString("\n"), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodyMedium)
            OutlinedButton(onClick = {
                activity?.let { copySecret(it, s.text) }
                chrome.say(chrome.text(R.string.copied))
            }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.sheet_copy)) }
            OutlinedButton(onClick = leave, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
        }
    }
    if (leaving) {
        ConfirmDialog(
            stringResource(R.string.sheet_leave_title),
            stringResource(R.string.sheet_leave_text),
            stringResource(R.string.sheet_leave),
            onConfirm = { nav.leave(screen) },
            onDismiss = { leaving = false },
        )
    }
}

/** What the restore screen holds; the sheet's text above all. */
private class Restore {
    var text by mutableStateOf("")
    var dir by mutableStateOf(File(Environment.getExternalStorageDirectory(), "Restauration").path)
    var started by mutableStateOf<Restored?>(null)
}

/** What the core did of a sheet: the folders it left where they were, by name, and what it noticed in the text. */
private class Restored(val present: List<String>, val warnings: List<String>)

/** Restoration from a recovery sheet and an untrusted node. */
@Composable
fun RestoreScreen(core: Core, screen: Screen, nav: Nav) {
    val chrome = LocalChrome.current
    val restore = screen.hold { Restore() }
    var scanning by rememberSaveable { mutableStateOf(false) }
    val allFiles = polled(every = 1500) { Environment.isExternalStorageManager() }
    NoCapture()
    Page(stringResource(R.string.restore_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            val started = restore.started
            if (started != null) {
                Group {
                    Item(stringResource(R.string.restore_started_title), stringResource(R.string.restore_started),
                        icon = { Badge(Glyphs.Check, Tone.GOOD) })
                    if (started.present.isNotEmpty()) Note(stringResource(R.string.restore_present, started.present.joinToString(", ")))
                    started.warnings.forEach { Note(label("restore_", it), Tone.ATTENTION.color()) }
                }
                Button(onClick = nav::goHome, Modifier.fillMaxWidth()) { Text(stringResource(R.string.done)) }
                return@Column
            }
            Text(stringResource(R.string.restore_text), style = MaterialTheme.typography.bodyLarge)
            Permissions(compact = true, only = setOf("files"))
            if (scanning) {
                WithCamera { QrScanner({ restore.text = it; scanning = false }, Modifier.fillMaxWidth()) }
                TextButton(onClick = { scanning = false }) { Text(stringResource(R.string.cancel)) }
            } else {
                OutlinedButton(onClick = { scanning = true }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.restore_scan)) }
            }
            OutlinedTextField(restore.text, { restore.text = it }, Modifier.fillMaxWidth(),
                label = { Text(stringResource(R.string.restore_sheet)) }, minLines = 3)
            OutlinedTextField(restore.dir, { restore.dir = it }, Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.restore_dir)) })
            ErrorText(screen.error)
            Button(enabled = !screen.busy && allFiles == true && restore.text.isNotBlank(), modifier = Modifier.fillMaxWidth(), onClick = {
                chrome.submit(then = { restore.started = it }) {
                    val done = JSONObject(core.api("POST", "/restore", JSONObject().put("sheet", restore.text).put("dir", restore.dir.trim())))
                    val present = done.optJSONArray("present").strings()
                    val names = if (present.isEmpty()) emptyMap() else folderNames(core)
                    Restored(present.map { names[it] ?: it }, done.optJSONArray("warnings").strings())
                }
            }) { Text(stringResource(R.string.restore_start)) }
        }
    }
}
