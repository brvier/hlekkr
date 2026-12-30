package fr.rvier.hlekkr.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.res.stringResource
import fr.rvier.hlekkr.R

/**
 * The strings that name values of the API, each called prefix + value with
 * dashes as underscores ("problem_" + "mass-deletion" is
 * problem_mass_deletion). Listed rather than looked up by name, so that the
 * build sees them used; mobile/strings_test.go checks that every problem
 * kind of the core is here, with its label and what to do about it.
 */
private val labelIds = intArrayOf(
    R.string.folder_state_idle,
    R.string.folder_state_scanning,
    R.string.folder_state_syncing,
    R.string.folder_state_error,
    R.string.network_unmetered,
    R.string.network_metered,
    R.string.network_none,
    R.string.type_sendreceive,
    R.string.type_sendonly,
    R.string.type_receiveonly,
    R.string.type_vault,
    R.string.trust_trusted,
    R.string.trust_untrusted,
    R.string.problem_root_missing,
    R.string.problem_no_file_access,
    R.string.problem_folder_error,
    R.string.problem_mass_deletion,
    R.string.problem_file_error,
    R.string.problem_conflict,
    R.string.problem_waiting_peer,
    R.string.problem_stale_device,
    R.string.problem_protocol_incompatible,
    R.string.problem_stalled,
    R.string.problem_untrusted_statement,
    R.string.problem_key_rotation_needed,
    R.string.problem_self_revoked,
    R.string.problem_hub_unreachable,
    R.string.problem_ddns_failed,
    R.string.problem_vault_tampered,
    R.string.problem_vault_block_corrupt,
    R.string.problem_vault_key_retired,
    R.string.problem_vault_unreadable,
    R.string.problem_no_recovery_sheet,
    R.string.problem_sheet_not_received,
    R.string.problem_restore_pending,
    R.string.problem_mobile_data_cap,
    R.string.problem_watch_unavailable,
    R.string.problem_share_one_sided,
    R.string.problem_folder_in_clear,
    R.string.problem_vault_purge_blocked,
    R.string.problem_config_missing,
    R.string.problem_config_changed,
    R.string.problem_config_invalid,
    R.string.problem_new_identity,
    R.string.problem_state_unreadable,
    R.string.problem_save_failed,
    R.string.problem_revocation_conflict,
    R.string.problem_revocation_kept,
    R.string.problem_clock_skew,
    R.string.problem_trust_mismatch,
    R.string.problem_folder_key_missing,
    R.string.problem_problems_truncated,
    R.string.help_root_missing,
    R.string.help_no_file_access,
    R.string.help_folder_error,
    R.string.help_mass_deletion,
    R.string.help_file_error,
    R.string.help_conflict,
    R.string.help_waiting_peer,
    R.string.help_stale_device,
    R.string.help_protocol_incompatible,
    R.string.help_stalled,
    R.string.help_untrusted_statement,
    R.string.help_key_rotation_needed,
    R.string.help_self_revoked,
    R.string.help_hub_unreachable,
    R.string.help_ddns_failed,
    R.string.help_vault_tampered,
    R.string.help_vault_block_corrupt,
    R.string.help_vault_key_retired,
    R.string.help_vault_unreadable,
    R.string.help_no_recovery_sheet,
    R.string.help_sheet_not_received,
    R.string.help_restore_pending,
    R.string.help_mobile_data_cap,
    R.string.help_watch_unavailable,
    R.string.help_share_one_sided,
    R.string.help_folder_in_clear,
    R.string.help_vault_purge_blocked,
    R.string.help_config_missing,
    R.string.help_config_changed,
    R.string.help_config_invalid,
    R.string.help_new_identity,
    R.string.help_state_unreadable,
    R.string.help_save_failed,
    R.string.help_revocation_conflict,
    R.string.help_revocation_kept,
    R.string.help_clock_skew,
    R.string.help_trust_mismatch,
    R.string.help_folder_key_missing,
    R.string.help_problems_truncated,
    R.string.restore_sheet_corrected,
    R.string.restore_sheet_unchecked,
)

/** The label of an API value (folder state, problem kind, trust…); the value itself when unknown. */
@Composable
fun label(prefix: String, value: String): String {
    val res = LocalResources.current
    val byName = remember(res) { labelIds.associateBy { res.getResourceEntryName(it) } }
    val id = byName[prefix + value.replace('-', '_')] ?: return value
    return stringResource(id)
}
