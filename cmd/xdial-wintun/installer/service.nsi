Unicode true
RequestExecutionLevel admin
ManifestDPIAware true
SetCompressor /SOLID lzma
CRCCheck force
!include "MUI2.nsh"
; Relative to this script: makensis runs in its directory. The Mac app icon, also embedded in the tray executable as resource 1.
!define MUI_ICON "xdial.ico"
!define MUI_UNICON "xdial.ico"
!include "x64.nsh"
!include "FileFunc.nsh"
; RequestExecutionLevel admin normally triggers UAC before .onInit. Keep an
; explicit token check so a policy that suppresses elevation cannot continue
; into service registration with a filtered token.
Function .onInit
 System::Call 'shell32::IsUserAnAdmin() i.r0'
 StrCmp $0 1 done
 MessageBox MB_ICONSTOP "管理员权限没有生效，网卡服务未安装。请右键此安装包，选择“以管理员身份运行”，完成 UAC 确认后重试。" /SD IDOK
 Abort
 done:
FunctionEnd
; REV is the edition and commit (Employee-5c3b8db) and identifies this
; installer to its uninstaller. VERSION is the four-part version Windows
; shows (0.1.0.1187), LABEL the same as the app shows it: 0.1.0 (1187).
!ifndef VERSION
!error "Pass -DVERSION=major.minor.patch.build"
!endif
!define APP "XDial"
; Keep the two shortcuts independent when both editions are installed.
!if "${MODE}" == "Public"
 !define LINKDIR "$SMPROGRAMS\XDial"
!else
 !define LINKDIR "$SMPROGRAMS"
!endif
!define DESKTOP_LINK "$DESKTOP\${APP}.lnk"
!define SHORTCUT "${LINKDIR}\${APP}.lnk"
; The subject of the company code-signing certificate.
!define PUBLISHER "X.D. Network Inc."
!define GUI "xdial-wintun-tray.exe"
!define KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\XDialWintun${MODE}"
!define ROOT "$PROGRAMFILES64\XDialWintun${MODE}"
Name "${APP}"
OutFile "${SETUP}"
VIProductVersion "${PE_VERSION}"
VIFileVersion "${PE_VERSION}"
!ifdef SIGN
; The uninstaller is written by makensis; sign it before it is embedded.
!uninstfinalize '${SIGN} "%1"' = 0
!endif
!define MUI_WELCOMEPAGE_TITLE "安装 XDial"
!define MUI_WELCOMEPAGE_TEXT "版本 ${LABEL}$\r$\n$\r$\n安装会注册自动启动的本机服务并创建 Wintun 虚拟网卡，可能安装驱动。服务仅供安装时的桌面用户使用。退出托盘后仍保留网卡。默认不会自动登录，可在设置的「启动与连接」开启。$\r$\n$\r$\n已安装同版别时将就地升级：断开连接，退出托盘，替换程序并重启服务。账号、配置、服务绑定的桌面用户和网卡驱动都会保留。$\r$\n$\r$\n点拨盘即使用已保存的账号连接，临时路由和 DNS 会影响所有应用。断开后清理，卸载时移除服务和网卡。"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_TEXT "从桌面或开始菜单打开「${APP}」。确认账号后，点击拨盘连接。请勿以管理员身份运行托盘。"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_COMPONENTS
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_UNPAGE_FINISH
!insertmacro MUI_LANGUAGE "SimpChinese"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "ProductName" "XDial"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "CompanyName" "${PUBLISHER}"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "LegalCopyright" "© ${PUBLISHER}"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "FileDescription" "${APP}安装程序"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "ProductVersion" "${LABEL}"
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "Comments" "${REV}"

!if "${MODE}" == "Employee"
!ifdef FULLREV
VIAddVersionKey /LANG=${LANG_SIMPCHINESE} "XDialUpdate" "xdial-windows-employee/amd64/${FULLREV}"
!endif
!endif

Var OldName
Var OldVersion
Var OldBuild
Var RegisteredVersion
Var InstallResult

; Programs and Features: publisher, version, size and commit. DisplayName
; and DisplayVersion are written by the callers, which may restore them.
!macro Describe
 WriteRegStr HKLM "${KEY}" "XDialBuild" "${REV}"
 WriteRegStr HKLM "${KEY}" "Publisher" "${PUBLISHER}"
 WriteRegStr HKLM "${KEY}" "Comments" "XDial"
 WriteRegDWORD HKLM "${KEY}" "VersionMajor" ${MAJOR}
 WriteRegDWORD HKLM "${KEY}" "VersionMinor" ${MINOR}
 ; The program and uninstaller in KiB. Upgrade backups do not count.
 ${GetSize} "$INSTDIR" "/M=*.exe /S=0K /G=0" $R0 $R1 $R2
 WriteRegDWORD HKLM "${KEY}" "EstimatedSize" $R0
!macroend

Section
 SetShellVarContext all
 SetRegView 64
 ${IfNot} ${RunningX64}
  SetErrorLevel 1
  Abort
 ${EndIf}
 ; Do not honor /D for the service image. A fresh install requires a fresh
 ; protected directory. An existing registration of this edition upgrades.
 StrCpy $INSTDIR "${ROOT}"
 ReadRegStr $0 HKLM "${KEY}" "InstallLocation"
 StrCmp $0 "" 0 upgrade
 ; In-app updates must never fall through to a fresh service installation.
 ${GetParameters} $2
 ClearErrors
 ${GetOptions} $2 "/UPDATEONLY" $3
 IfErrors +2
 Goto collision
 IfFileExists "${SHORTCUT}" collision
 System::Call 'kernel32::CreateDirectoryW(w "$INSTDIR", p 0) i.r0'
 StrCmp $0 0 collision
 ClearErrors
 SetOutPath "$INSTDIR"
 IfErrors failed
 File /oname=${GUI} "${PAYLOAD}"
 IfErrors failed
 WriteUninstaller "$INSTDIR\Uninstall.exe"
 IfErrors failed
 CreateDirectory "${LINKDIR}"
 CreateShortCut "${SHORTCUT}" "$INSTDIR\${GUI}"
 IfErrors failed
 WriteRegStr HKLM "${KEY}" "DisplayName" "${APP}"
 WriteRegStr HKLM "${KEY}" "DisplayVersion" "${REGISTERED_VERSION}"
 WriteRegStr HKLM "${KEY}" "InstallLocation" "$INSTDIR"
 WriteRegStr HKLM "${KEY}" "DisplayIcon" "$INSTDIR\${GUI}"
 WriteRegStr HKLM "${KEY}" "UninstallString" '$\"$INSTDIR\Uninstall.exe$\"'
 WriteRegDWORD HKLM "${KEY}" "NoModify" 1
 WriteRegDWORD HKLM "${KEY}" "NoRepair" 1
 IfErrors failed
 ; GetSize clears the error flag, so check before and after.
 !insertmacro Describe
 IfErrors failed
 ExecWait '"$INSTDIR\${GUI}" -install-adapter' $InstallResult
 IfErrors failed
 StrCmp $InstallResult 0 done failed
 collision:
 MessageBox MB_ICONSTOP "已有的安装目录、注册信息或服务与本安装包不符，无法就地升级。请先在「已安装的应用」卸载原来的 XDial，再运行本安装包。账号和配置会保留。" /SD IDOK
 SetErrorLevel 1
 Abort
 failed:
 DeleteRegKey HKLM "${KEY}"
 Delete "${SHORTCUT}"
 Delete "$INSTDIR\Uninstall.exe"
 Delete "$INSTDIR\${GUI}"
 SetOutPath "$TEMP"
 RMDir "$INSTDIR"
 StrCmp $InstallResult 47 owner_refused
 MessageBox MB_ICONSTOP "网卡服务安装失败，可能是管理员授权或 Windows 安全策略未允许创建服务。请右键此安装包，选择“以管理员身份运行”，完成 UAC 确认后重试。若仍失败，请检查 Windows 服务和驱动安装策略。" /SD IDOK
 Goto install_abort
 owner_refused:
 MessageBox MB_ICONSTOP "无法确认当前桌面用户，或已有 XDial 服务与本次安装不匹配。请登录原安装账户，在 Windows 桌面重新运行安装包。若仍失败，请联系 IT 核实并清理残留服务后重试。" /SD IDOK
 install_abort:
 SetErrorLevel 1
 Abort

 ; In-place upgrade of this edition. Only the fixed directory qualifies. The
 ; staged helper rechecks the registration, directory and service binding.
 upgrade:
 StrCmp $0 "${ROOT}" 0 collision
 ; $1 records an uninstaller that a rollback could not restore.
 StrCpy $1 0
 ReadRegStr $OldName HKLM "${KEY}" "DisplayName"
 ReadRegStr $OldVersion HKLM "${KEY}" "DisplayVersion"
 ReadRegStr $OldBuild HKLM "${KEY}" "XDialBuild"
 ; Do not overwrite an unrelated shortcut during migration.
 StrCmp $OldName "${APP}" +2
 IfFileExists "${SHORTCUT}" collision
 ; Pre-version_code restart helpers check the short DisplayVersion after
 ; a silent upgrade. Manual installation and new clients use the full code.
 StrCpy $RegisteredVersion "${REGISTERED_VERSION}"
 ${GetParameters} $2
 ClearErrors
 ${GetOptions} $2 "/UPDATEONLY" $3
 IfErrors display_ready
 ClearErrors
 ${GetOptions} $2 "/FULLCODE" $3
 IfErrors 0 display_ready
 StrCpy $RegisteredVersion "${LEGACY_VERSION}"
 display_ready:
 ClearErrors
 ; Stage both files first. A failure here changes nothing.
 InitPluginsDir
 ClearErrors
 File /oname=$PLUGINSDIR\${GUI} "${PAYLOAD}"
 IfErrors upgrade_untouched
 WriteUninstaller "$PLUGINSDIR\Uninstall.exe"
 IfErrors upgrade_untouched
 ; End the trays and stop the service. The helper restarts the service on
 ; failure. 40 means nothing was changed, 41 the old service runs again.
 ExecWait '"$PLUGINSDIR\${GUI}" -upgrade-adapter stop' $0
 IfErrors upgrade_untouched
 StrCmp $0 0 upgrade_stopped
 StrCmp $0 40 collision
 StrCmp $0 41 upgrade_kept upgrade_broken
 upgrade_stopped:
 ; Backups left by an interrupted attempt must not shadow this one.
 Delete "$INSTDIR\${GUI}.upgrade-old"
 Delete "$INSTDIR\Uninstall.exe.upgrade-old"
 IfFileExists "$INSTDIR\${GUI}.upgrade-old" upgrade_restart
 IfFileExists "$INSTDIR\Uninstall.exe.upgrade-old" upgrade_restart
 ClearErrors
 Rename "$INSTDIR\${GUI}" "$INSTDIR\${GUI}.upgrade-old"
 IfErrors upgrade_restart
 Rename "$INSTDIR\Uninstall.exe" "$INSTDIR\Uninstall.exe.upgrade-old"
 IfErrors upgrade_restore
 System::Call 'kernel32::CopyFileW(w "$PLUGINSDIR\${GUI}", w "$INSTDIR\${GUI}", i 1) i.r0'
 StrCmp $0 0 upgrade_restore
 System::Call 'kernel32::CopyFileW(w "$PLUGINSDIR\Uninstall.exe", w "$INSTDIR\Uninstall.exe", i 1) i.r0'
 StrCmp $0 0 upgrade_restore
 ClearErrors
 SetOutPath "$INSTDIR"
 WriteRegStr HKLM "${KEY}" "DisplayName" "${APP}"
 WriteRegStr HKLM "${KEY}" "DisplayVersion" "$RegisteredVersion"
 WriteRegStr HKLM "${KEY}" "DisplayIcon" "$INSTDIR\${GUI}"
 IfErrors upgrade_restore
 !insertmacro Describe
 CreateDirectory "${LINKDIR}"
 CreateShortCut "${SHORTCUT}" "$INSTDIR\${GUI}"
 IfErrors upgrade_restore
 ; The service keeps its name, image path and bound desktop user.
 ExecWait '"$PLUGINSDIR\${GUI}" -upgrade-adapter start' $0
 IfErrors upgrade_unstart
 StrCmp $0 0 0 upgrade_unstart
 StrCmp $OldName "${APP}" +2
 Delete "$SMPROGRAMS\$OldName.lnk"
 Delete "$INSTDIR\${GUI}.upgrade-old"
 Delete "$INSTDIR\Uninstall.exe.upgrade-old"
 Goto done
 upgrade_unstart:
 ; The new image did not reach Running. Release it before restoring.
 ExecWait '"$PLUGINSDIR\${GUI}" -upgrade-adapter stop' $0
 IfErrors upgrade_broken
 StrCmp $0 0 0 upgrade_broken
 upgrade_restore:
 ; Put back whatever was replaced, then start the previous image.
 StrCmp $OldName "${APP}" +2
 Delete "${SHORTCUT}"
 WriteRegStr HKLM "${KEY}" "DisplayName" "$OldName"
 WriteRegStr HKLM "${KEY}" "DisplayVersion" "$OldVersion"
 ; Older uninstallers read the revision from DisplayVersion instead.
 StrCmp $OldBuild "" 0 +3
 DeleteRegValue HKLM "${KEY}" "XDialBuild"
 Goto +2
 WriteRegStr HKLM "${KEY}" "XDialBuild" "$OldBuild"
 IfFileExists "$INSTDIR\Uninstall.exe.upgrade-old" 0 upgrade_restore_gui
 Delete "$INSTDIR\Uninstall.exe"
 ClearErrors
 Rename "$INSTDIR\Uninstall.exe.upgrade-old" "$INSTDIR\Uninstall.exe"
 IfErrors 0 upgrade_restore_gui
 StrCpy $1 1
 upgrade_restore_gui:
 IfFileExists "$INSTDIR\${GUI}.upgrade-old" 0 upgrade_restart
 Delete "$INSTDIR\${GUI}"
 ClearErrors
 Rename "$INSTDIR\${GUI}.upgrade-old" "$INSTDIR\${GUI}"
 IfErrors upgrade_broken
 upgrade_restart:
 ExecWait '"$PLUGINSDIR\${GUI}" -upgrade-adapter start' $0
 IfErrors upgrade_broken
 StrCmp $0 0 0 upgrade_broken
 StrCmp $1 0 upgrade_kept upgrade_broken
 upgrade_untouched:
 WriteRegStr HKLM "${KEY}" "UpdateResult" "unchanged"
 MessageBox MB_ICONSTOP "未能准备升级，原版本未改动。" /SD IDOK
 SetErrorLevel 1
 Abort
 upgrade_kept:
 WriteRegStr HKLM "${KEY}" "UpdateResult" "restored"
 MessageBox MB_ICONSTOP "升级未完成，原版本已恢复运行。请从开始菜单重新打开托盘，稍后再试。" /SD IDOK
 SetErrorLevel 1
 Abort
 upgrade_broken:
 WriteRegStr HKLM "${KEY}" "UpdateResult" "broken"
 MessageBox MB_ICONSTOP "升级未完成，且未能恢复原网卡服务。请在「已安装的应用」卸载 XDial 后重新安装。账号和配置会保留。" /SD IDOK
 SetErrorLevel 1
 Abort
 done:
 WriteRegStr HKLM "${KEY}" "UpdateResult" "success"
 ; Both a successful new install and an upgrade arrive here. Use the common
 ; desktop so elevation with a different admin account still gives the user
 ; the shortcut. Copy the Start link without replacing any existing file.
 IfFileExists "${DESKTOP_LINK}" desktop_done
 System::Call 'kernel32::CopyFileW(w "${SHORTCUT}", w "${DESKTOP_LINK}", i 1) i.r0'
 StrCmp $0 0 desktop_failed
 ClearErrors
 GetFileTime "${DESKTOP_LINK}" $0 $1
 IfErrors desktop_done
 WriteRegStr HKLM "${KEY}" "DesktopShortcutTime" "$0:$1"
 Goto desktop_done
 desktop_failed:
 MessageBox MB_ICONEXCLAMATION "未能创建桌面快捷方式，请从开始菜单打开 XDial。" /SD IDOK
 desktop_done:
 ClearErrors
SectionEnd

; Off by default, and silent uninstalls keep the data. The section itself
; is empty; the main section below reads its state.
Section /o "un.删除所有数据（配置和已保存的账号）" SecData
SectionEnd

Section "-Uninstall"
 SetShellVarContext all
 SetRegView 64
 StrCmp $INSTDIR "${ROOT}" 0 failed
 ReadRegStr $0 HKLM "${KEY}" "XDialBuild"
 StrCmp $0 "${REV}" 0 failed
 ; $2 is 1 when the data was to be deleted but stays in place.
 StrCpy $2 0
 SectionGetFlags ${SecData} $1
 IntOp $1 $1 & ${SF_SELECTED}
 ClearErrors
 StrCmp $1 0 keep_data
 ; 46: a tray is running, nothing changed. 45: the service is removed but
 ; the data is kept or only partly deleted.
 ExecWait '"$INSTDIR\${GUI}" -remove-adapter -delete-data' $0
 IfErrors failed
 StrCmp $0 46 tray_running
 StrCmp $0 45 0 +3
 StrCpy $2 1
 StrCpy $0 0
 Goto removed
 keep_data:
 ExecWait '"$INSTDIR\${GUI}" -remove-adapter' $0
 IfErrors failed
 removed:
 StrCmp $0 0 0 failed
 Delete "$INSTDIR\${GUI}"
 IfErrors failed
 Delete "${SHORTCUT}"
 !if "${MODE}" == "Public"
  RMDir "${LINKDIR}"
 !endif
 ; Keep an existing shortcut from another edition or a user replacement.
 ReadRegStr $0 HKLM "${KEY}" "DesktopShortcutTime"
 StrCmp $0 "" desktop_kept
 ClearErrors
 GetFileTime "${DESKTOP_LINK}" $3 $4
 IfErrors desktop_kept
 StrCmp $0 "$3:$4" 0 desktop_kept
 Delete "${DESKTOP_LINK}"
 desktop_kept:
 DeleteRegValue HKCU "Software\Microsoft\Windows\CurrentVersion\Run" "XDialWintun${MODE}"
 DeleteRegKey HKLM "${KEY}"
 Delete "$INSTDIR\Uninstall.exe"
 Delete "$INSTDIR\${GUI}.upgrade-old"
 Delete "$INSTDIR\Uninstall.exe.upgrade-old"
 RMDir "$INSTDIR"
 StrCmp $2 0 done
 MessageBox MB_ICONEXCLAMATION "程序已卸载，但配置和账号未能全部删除。只有服务绑定的桌面用户登录时才能删除。可在该用户的 %LOCALAPPDATA%\XDial-Wintun 中手动删除此版别的文件夹。" /SD IDOK
 Goto done
 tray_running:
 MessageBox MB_ICONSTOP "XDial 托盘仍在运行，未做任何更改。请先从托盘菜单退出，再卸载。" /SD IDOK
 SetErrorLevel 1
 Abort
 failed:
 MessageBox MB_ICONSTOP "请先断开连接并正常退出此版本的托盘，再从系统设置卸载。" /SD IDOK
 SetErrorLevel 1
 Abort
 done:
SectionEnd

!insertmacro MUI_UNFUNCTION_DESCRIPTION_BEGIN
 !insertmacro MUI_DESCRIPTION_TEXT ${SecData} "删除服务绑定的桌面用户在本机保存的此版别配置库、启动设置和加密账号。便携版的同版别也使用这些数据。不勾选则保留，重新安装后可继续使用。"
!insertmacro MUI_UNFUNCTION_DESCRIPTION_END
