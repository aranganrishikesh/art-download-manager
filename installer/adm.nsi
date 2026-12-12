; Art Download Manager (ADM) - Windows installer (NSIS 3)
;
; Per-user install: no administrator rights and no UAC prompt. Installs to
; %LOCALAPPDATA%\Programs\Art Download Manager, adds a Start menu shortcut, an
; entry in Settings > Apps (with an uninstaller), and optionally a desktop
; shortcut and "start with Windows" (minimised to the notification area).
;
; Build (from the repository root, after building dist/ADM.exe):
;   makensis -DVERSION=2.2.0 installer/adm.nsi
; makensis runs on Windows, Linux and macOS (apt install nsis / brew install makensis).
; Optional code signing: pass -DSIGNCMD="<command with %1 for the file>" and the
; installer and uninstaller are signed while they are built.

Target amd64-unicode  ; ADM itself is 64-bit only
ManifestDPIAware true
ManifestSupportedOS all

!ifndef VERSION
  !define VERSION "2.2.0"
!endif
!ifndef SRCDIR
  !define SRCDIR "../dist"
!endif
!ifndef OUTFILE
  !define OUTFILE "../dist/ADM-Setup-${VERSION}.exe"
!endif

!define APPNAME   "Art Download Manager"
!define COMPANY   "Art Download Manager contributors"
!define EXE       "ADM.exe"
!define UNINSTKEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\ArtDownloadManager"
!define RUNKEY    "Software\Microsoft\Windows\CurrentVersion\Run"
!define URL       "https://github.com/aranganrishikesh/art-download-manager"

!ifdef SIGNCMD
  !finalize '${SIGNCMD}'
  !uninstfinalize '${SIGNCMD}'
!endif

Name "${APPNAME}"
Caption "${APPNAME} ${VERSION} Setup"
BrandingText "${APPNAME} ${VERSION}"
OutFile "${OUTFILE}"
RequestExecutionLevel user
InstallDir "$LOCALAPPDATA\Programs\${APPNAME}"
InstallDirRegKey HKCU "${UNINSTKEY}" "InstallLocation"
SetCompressor /SOLID lzma
ShowInstDetails nevershow
ShowUninstDetails nevershow

VIProductVersion "${VERSION}.0"
VIAddVersionKey "ProductName" "${APPNAME}"
VIAddVersionKey "CompanyName" "${COMPANY}"
VIAddVersionKey "FileDescription" "${APPNAME} Setup"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "LegalCopyright" "Copyright (C) 2026 ${COMPANY}. MIT License."

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "FileFunc.nsh"

!define MUI_ICON "../cmd/adm/winres/adm.ico"
!define MUI_UNICON "../cmd/adm/winres/adm.ico"
!define MUI_ABORTWARNING
!define MUI_COMPONENTSPAGE_SMALLDESC
!define MUI_WELCOMEPAGE_TITLE "Install ${APPNAME}"
!define MUI_WELCOMEPAGE_TEXT "Fast, resumable downloads with multiple connections, a browser extension for the videos you watch, and built-in peer-to-peer sharing.$\r$\n$\r$\nADM installs for your Windows account only, so it doesn't need administrator rights.$\r$\n$\r$\nClick Next to continue."
!define MUI_FINISHPAGE_RUN "$INSTDIR\${EXE}"
!define MUI_FINISHPAGE_RUN_TEXT "Start ${APPNAME} now"
!define MUI_FINISHPAGE_LINK "Project page and help"
!define MUI_FINISHPAGE_LINK_LOCATION "${URL}"

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_LICENSE "../LICENSE"
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH

!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES

!insertmacro MUI_LANGUAGE "English"

; ---------------------------------------------------------------------------
; close a running ADM so its files can be replaced (ADM saves and exits cleanly)
!macro CloseADM
  ${If} ${FileExists} "$INSTDIR\${EXE}"
    DetailPrint "Closing ${APPNAME}..."
    ExecWait '"$INSTDIR\${EXE}" --quit'
  ${EndIf}
!macroend

Section "${APPNAME}" SecMain
  SectionIn RO
  !insertmacro CloseADM
  SetOutPath "$INSTDIR"
  SetOverwrite on
  File "${SRCDIR}/${EXE}"
  File "/oname=LICENSE.txt" "../LICENSE"
  WriteUninstaller "$INSTDIR\Uninstall.exe"

  CreateShortcut "$SMPROGRAMS\${APPNAME}.lnk" "$INSTDIR\${EXE}" "" "$INSTDIR\${EXE}" 0 SW_SHOWNORMAL "" "Downloads, videos and peer-to-peer"

  WriteRegStr HKCU "${UNINSTKEY}" "DisplayName" "${APPNAME}"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINSTKEY}" "DisplayIcon" "$INSTDIR\${EXE},0"
  WriteRegStr HKCU "${UNINSTKEY}" "Publisher" "${COMPANY}"
  WriteRegStr HKCU "${UNINSTKEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINSTKEY}" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegStr HKCU "${UNINSTKEY}" "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
  WriteRegStr HKCU "${UNINSTKEY}" "URLInfoAbout" "${URL}"
  WriteRegStr HKCU "${UNINSTKEY}" "HelpLink" "${URL}/issues"
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINSTKEY}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKCU "${UNINSTKEY}" "EstimatedSize" "$0"
SectionEnd

Section "Start with Windows" SecStartup
  WriteRegStr HKCU "${RUNKEY}" "ArtDownloadManager" '"$INSTDIR\${EXE}" --minimized'
SectionEnd

Section "Desktop shortcut" SecDesktop
  CreateShortcut "$DESKTOP\${APPNAME}.lnk" "$INSTDIR\${EXE}"
SectionEnd

!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SecMain} "The app (about 10 MB)."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecStartup} "Start ADM quietly in the notification area when you sign in, so your browser can always hand it downloads."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecDesktop} "Put a shortcut on the desktop."
!insertmacro MUI_FUNCTION_DESCRIPTION_END

Function .onInit
  ; an update keeps the user's earlier choice about starting with Windows
  ReadRegStr $0 HKCU "${UNINSTKEY}" "InstallLocation"
  ${If} $0 != ""
    ReadRegStr $1 HKCU "${RUNKEY}" "ArtDownloadManager"
    ${If} $1 == ""
      SectionSetFlags ${SecStartup} 0
    ${EndIf}
    ${IfNot} ${FileExists} "$DESKTOP\${APPNAME}.lnk"
      SectionSetFlags ${SecDesktop} 0
    ${EndIf}
  ${Else}
    SectionSetFlags ${SecDesktop} 0
  ${EndIf}
FunctionEnd

; ---------------------------------------------------------------------------
Section "Uninstall"
  ${If} ${FileExists} "$INSTDIR\${EXE}"
    ExecWait '"$INSTDIR\${EXE}" --quit'
  ${EndIf}
  Delete "$INSTDIR\${EXE}"
  Delete "$INSTDIR\LICENSE.txt"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir "$INSTDIR"
  Delete "$SMPROGRAMS\${APPNAME}.lnk"
  Delete "$DESKTOP\${APPNAME}.lnk"
  DeleteRegValue HKCU "${RUNKEY}" "ArtDownloadManager"
  DeleteRegKey HKCU "${UNINSTKEY}"
  ; the app window's browser profile is just a cache
  RMDir /r "$LOCALAPPDATA\ADM\window"
  IfSilent done
  MessageBox MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2 "Also delete your ADM settings and download list?$\r$\n$\r$\nFiles you downloaded are never deleted." IDNO done
    RMDir /r "$APPDATA\ADM"
    RMDir /r "$LOCALAPPDATA\ADM"
  done:
SectionEnd
