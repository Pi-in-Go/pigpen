;;;; Offline checks of the event reader and the run state: sbcl --script tests/parser-tests.lisp <path to the staged pig-sdk.asd> (no Autolith, no model).
(require :asdf)
(asdf:load-asd (truename (car (last sb-ext:*posix-argv*))))
(asdf:load-system "pig-sdk")
(load (merge-pathnames "../autolith-bridge.lisp" *load-truename*))
(in-package "autolith-bridge")

(defvar *failures* 0)
(defmacro check (what form) `(unless ,form (incf *failures*) (format t "FAIL ~A~%" ,what)))

(let* ((text (slurp (merge-pathnames "sample-events.sexp" *load-truename*))) (run (make-run :id "t")))
  (multiple-value-bind (forms end) (read-data-forms text 0)
    (check "14 records, including the multi-line one" (= (length forms) 14))
    (check "all consumed" (>= end (length (string-right-trim '(#\Newline) text))))
    (dolist (f forms) (apply-event run f))
    (check "final state" (equal (run-state run) "succeeded"))
    (check "seq" (= (run-seq run) 13))
    (check "tools, a finish reported twice counted once" (and (= (run-tools-started run) 2) (= (run-tools-finished run) 2) (= (run-tools-failed run) 1)))
    (check "progress counted" (= (run-progress run) 1))
    (check "omitted" (= (run-omitted run) 3))
    (check "usage adds tokens per request, counts requests once" (and (= (run-total run 0) 4100) (= (run-total run 1) 390) (= (run-total run 2) 2)))
    (check "no tool left running" (null (run-tool run)))))

;; a record still being written is left for the next read, then completes
(let* ((a "(:AUTOLITH-EVENT :VERSION 1 :SEQ 1 :KIND :RUN-STARTED :DATA NIL)") (b "(:AUTOLITH-EVENT :VERSION 1 :SEQ 2 :KIND :JOB-STARTED :DATA (:JOB-ID \"x\")")
       (partial (format nil "~A~%~A" a b)))
  (multiple-value-bind (forms end) (read-data-forms partial 0)
    (check "one complete form" (= (length forms) 1))
    (multiple-value-bind (more end2) (read-data-forms (concatenate 'string partial ")" (string #\Newline)) end)
      (check "the rest completes" (and (= (length more) 1) (> end2 end))))))

;; *read-eval* is off: a hostile record is an error, never evaluated
(check "#. refused" (handler-case (progn (read-data-forms "#.(error \"evaluated\")" 0) nil) (error (e) (not (search "evaluated" (princ-to-string e))))))

;; a primary session's conversation file (a real one, from the run that redefined knowledge-format-duration): tool results, usage, the answer
(let* ((run (make-run :id "s")) (text (slurp (merge-pathnames "sample-session.sexp" *load-truename*))))
  (funcall (file-poller (lambda () text) (lambda (record) (apply-record run record))))
  (check "session: four tools started and finished" (and (= (run-tools-started run) 4) (= (run-tools-finished run) 4) (= (run-tools-failed run) 0)))
  (check "session: five requests" (= (run-total run 2) 5))
  (check "session: tool results noted in order" (and (= (length (run-notes run)) 4) (search "self.redefine ok" (second (run-notes run))) (search "self.exercise ok" (third (run-notes run))) (search "self.commit ok" (fourth (run-notes run)))))
  (check "session: the answer is the last assistant text" (and (stringp (run-answer run)) (search "private image commit" (run-answer run))))
  (check "session id from the detached start line" (equal (session-id (format nil "Conversation 3-2XYLzs  PID 3654750~%")) "32XYLzs")))

;; the job file: keywords and NIL unqualified (Autolith rejects "COMMON-LISP:NIL"), and it reads back as the same job
(let ((path "/tmp/autolith-bridge-test-job.sexp"))
  (write-job path "j1" "task" (format nil "fix \"it\"~%now") 120)
  (let* ((text (slurp path)) (job (first (read-data-forms text 0))))
    (check "no COMMON-LISP: prefix" (not (search "COMMON-LISP:" text)))
    (check "prompt round-trips" (equal (getf (rest job) :prompt) (format nil "fix \"it\"~%now")))
    (check ":input NIL present" (and (member :input (rest job)) (null (getf (rest job) :input))))
    (check "contract kept" (equal (getf (rest job) :output-contract) *contract*)))
  (delete-file path))

;; the result envelope
(let ((r (first (read-data-forms "(:AUTOLITH-JOB-RESULT :VERSION 1 :ID \"j\" :STATUS :SUCCEEDED :RESULT (:OBJECT (\"summary\" \"did it\") (\"evidence\" \"line 1
line 2\")))" 0))))
  (let ((out (outcome (make-run :id "j") nil r "" nil)))
    (check "success text" (search "summary:" (gethash "content" out)))
    (check "multi-line string kept" (search "line 1" (gethash "content" out)))))
(let ((r (first (read-data-forms "(:AUTOLITH-JOB-RESULT :VERSION 1 :ID \"j\" :STATUS :TIMED-OUT :FAILURE (:CATEGORY :TIMEOUT :MESSAGE \"The job exceeded 5 seconds.\"))" 0))))
  (let ((out (outcome (make-run :id "j") nil r "" nil)))
    (check "failure is an error with category and status" (and (eq (gethash "is_error" out) t) (search "timed-out" (gethash "content" out)) (search "category timeout" (gethash "content" out))))))

;; validate-temp-dir rejects empty, relative or failing mktemp output before unwind-protect can delete anything
(check "validate-temp-dir accepts absolute dir" (equal (validate-temp-dir (pig::make-exec-result (format nil "/tmp/autolith-bridge.abc~%") "" 0 nil nil)) "/tmp/autolith-bridge.abc"))
(check "validate-temp-dir rejects empty stdout" (handler-case (progn (validate-temp-dir (pig::make-exec-result "" "" 0 nil nil)) nil) (error () t)))
(check "validate-temp-dir rejects relative path" (handler-case (progn (validate-temp-dir (pig::make-exec-result "rel/dir" "" 0 nil nil)) nil) (error () t)))
(check "validate-temp-dir rejects nonzero exit" (handler-case (progn (validate-temp-dir (pig::make-exec-result "/tmp/autolith-bridge.abc" "err" 1 nil nil)) nil) (error () t)))

;; apply-record caps single-line tool output notes at 160 characters
(let ((run (make-run :id "cap"))
      (long (make-string 500 :initial-element #\a)))
  (apply-record run `(:tool-result :tool "bash" :status :ok :output ,long))
  (check "note capped at 160 chars when no newline" (= (length (first (run-notes run))) (+ (length "bash ok: ") 160))))

;; file-poller isolates a signaling record so later records in the same read still apply
(let ((seen '()) (errs 0))
  (funcall (file-poller (lambda () "(:a) (:boom) (:b)")
                        (lambda (form) (if (eq (first form) :boom) (error "bad record") (push (first form) seen)))
                        (lambda (e) (declare (ignore e)) (incf errs))))
  (check "file-poller applies records after a failing one" (and (equal (nreverse seen) '(:a :b)) (= errs 1))))

;; Autolith version parsing and CLI style selection (top-level >= 0.67.47 vs legacy localgroup < 0.67.47)
(check "parse-autolith-version parses clingon output" (equal (parse-autolith-version (format nil "autolith version 0.67.66~%")) '(0 67 66)))
(check "parse-autolith-version parses dev suffix" (equal (parse-autolith-version "autolith version 0.67.47-dev.2") '(0 67 47)))
(check "parse-autolith-version parses v0.85.0" (equal (parse-autolith-version (format nil "autolith version 0.85.0~%")) '(0 85 0)))
(check "parse-autolith-version returns nil on empty" (null (parse-autolith-version "")))
(check "cli-style-for-version: 0.67.24 -> :localgroup" (eq (cli-style-for-version "autolith version 0.67.24") :localgroup))
(check "cli-style-for-version: 0.67.46 -> :localgroup" (eq (cli-style-for-version "autolith version 0.67.46") :localgroup))
(check "cli-style-for-version: 0.67.47 -> :top-level" (eq (cli-style-for-version "autolith version 0.67.47") :top-level))
(check "cli-style-for-version: 0.67.66 -> :top-level" (eq (cli-style-for-version "autolith version 0.67.66") :top-level))
(check "cli-style-for-version: 0.68.0 -> :top-level" (eq (cli-style-for-version "autolith version 0.68.0") :top-level))
(check "cli-style-for-version: 0.85.0 -> :top-level" (eq (cli-style-for-version "autolith version 0.85.0") :top-level))
(check "cli-style-for-version: unparseable defaults to :top-level" (eq (cli-style-for-version "unknown") :top-level))

;; Job mode selection: run-job exists only before 0.68.0; 0.68.0+ (including v0.85.0) uses the scripted primary session
(check "job-mode-for-version: 0.67.24 -> :run-job" (eq (job-mode-for-version "autolith version 0.67.24") :run-job))
(check "job-mode-for-version: 0.67.47 -> :run-job" (eq (job-mode-for-version "autolith version 0.67.47") :run-job))
(check "job-mode-for-version: 0.67.66 -> :run-job" (eq (job-mode-for-version (format nil "autolith version 0.67.66~%")) :run-job))
(check "job-mode-for-version: 0.68.0 -> :scripted" (eq (job-mode-for-version "autolith version 0.68.0") :scripted))
(check "job-mode-for-version: 0.77.0 -> :scripted" (eq (job-mode-for-version "autolith version 0.77.0") :scripted))
(check "job-mode-for-version: 0.85.0 -> :scripted" (eq (job-mode-for-version (format nil "autolith version 0.85.0~%")) :scripted))
(check "job-mode-for-version: dev suffix 0.85.0 -> :scripted" (eq (job-mode-for-version "autolith version 0.85.0-dev.1") :scripted))
(check "job-mode-for-version: unknown/unparseable -> :scripted" (and (eq (job-mode-for-version "unknown") :scripted)
                                                                      (eq (job-mode-for-version "") :scripted)))

;; CLI argv builders for both forms, including -- before free-text prompts starting with - or --
(check "run-job-args" (equal (run-job-args "sandbox" "/tmp/j.sexp" "/tmp/r.sexp")
                             '("--permissions" "sandbox" "run-job" "--input" "/tmp/j.sexp" "--output" "/tmp/r.sexp" "--events" "sexp")))
(check "detached-args without model" (equal (detached-args nil) '("--detached" "--permissions" "auto")))
(check "detached-args with model" (equal (detached-args "copilot/claude-sonnet-5.5") '("--detached" "--permissions" "auto" "--model" "copilot/claude-sonnet-5.5")))
(check "status-args" (equal (status-args) '("localgroup" "status" "--sexp")))
(check "tell-args puts -- before target and prompt" (equal (tell-args "32XYLzs" "hello") '("localgroup" "tell" "--" "32XYLzs" "hello")))
(check "tell-args protects a prompt starting with --" (equal (tell-args "32XYLzs" "--help") '("localgroup" "tell" "--" "32XYLzs" "--help")))
(check "stop-session-args uses localgroup kill --" (equal (stop-session-args "32XYLzs") '("localgroup" "kill" "--" "32XYLzs")))

;; the scripted submission: one line, never Lisp or a slash command in Autolith's reader
(check "script-submission keeps plain prose" (equal (script-submission "fix the parser") "fix the parser"))
(check "script-submission joins lines" (equal (script-submission (format nil "first~%second~C~%third" #\Return)) "first second  third"))
(check "script-submission prefixes a Lisp form" (equal (script-submission "(delete-file \"x\")") "Task: (delete-file \"x\")"))
(check "script-submission prefixes a form after leading blanks" (equal (script-submission (format nil "  ~C(ql:quickload :x)" #\Tab)) "Task: (ql:quickload :x)"))
(check "script-submission prefixes the async Lisp prefix" (equal (script-submission "? (sleep 1)") "Task: ? (sleep 1)"))
(check "script-submission prefixes a slash" (equal (script-submission "/model x") "Task: /model x"))
(check "script-submission refuses a blank prompt" (handler-case (progn (script-submission (format nil "  ~%")) nil) (error () t)))

;; the CLI style probe is cached only once Autolith answered
(let ((real (fdefinition 'pig:ctx-exec)) (calls 0))
  (unwind-protect
       (progn
         (setf *autolith-cli-style* nil)
         (setf (fdefinition 'pig:ctx-exec) (lambda (&rest args) (declare (ignore args)) (incf calls) (pig::make-exec-result "" "not found" 127 nil nil)))
         (check "a failed probe assumes :top-level" (eq (autolith-cli-style nil) :top-level))
         (check "a failed probe is not cached" (null *autolith-cli-style*))
         (setf (fdefinition 'pig:ctx-exec) (lambda (&rest args) (declare (ignore args)) (incf calls) (pig::make-exec-result (format nil "autolith version 0.67.24~%") "" 0 nil nil)))
         (check "an answered probe selects the style" (eq (autolith-cli-style nil) :localgroup))
         (check "an answered probe is cached" (and (eq (autolith-cli-style nil) :localgroup) (= calls 2))))
    (setf (fdefinition 'pig:ctx-exec) real (symbol-value '*autolith-cli-style*) nil)))

;; job-mode probe cache: failed probe assumes :scripted and is not cached; answered probes are cached
(let ((real (fdefinition 'pig:ctx-exec)) (calls 0))
  (unwind-protect
       (progn
         (setf *autolith-job-mode* nil)
         (setf (fdefinition 'pig:ctx-exec) (lambda (&rest args) (declare (ignore args)) (incf calls) (pig::make-exec-result "" "not found" 127 nil nil)))
         (check "job-mode: a failed probe assumes :scripted" (eq (autolith-job-mode nil) :scripted))
         (check "job-mode: a failed probe is not cached" (null *autolith-job-mode*))
         (setf (fdefinition 'pig:ctx-exec) (lambda (&rest args) (declare (ignore args)) (incf calls) (pig::make-exec-result (format nil "autolith version 0.85.0~%") "" 0 nil nil)))
         (check "job-mode: 0.85.0 selects :scripted" (eq (autolith-job-mode nil) :scripted))
         (check "job-mode: an answered probe is cached" (and (eq (autolith-job-mode nil) :scripted) (= calls 2)))
         (setf *autolith-job-mode* nil)
         (setf (fdefinition 'pig:ctx-exec) (lambda (&rest args) (declare (ignore args)) (incf calls) (pig::make-exec-result (format nil "autolith version 0.67.66~%") "" 0 nil nil)))
         (check "job-mode: 0.67.66 selects :run-job" (eq (autolith-job-mode nil) :run-job)))
    (setf (fdefinition 'pig:ctx-exec) real (symbol-value '*autolith-job-mode*) nil)))

(check "scripted-session-args without model" (equal (scripted-session-args nil) '("--permissions" "auto")))
(check "scripted-session-args with model" (equal (scripted-session-args "stub/stub-1") '("--permissions" "auto" "--model" "stub/stub-1")))
(check "scripted-session-args sandbox without model" (equal (scripted-session-args nil "sandbox") '("--permissions" "sandbox")))
(check "scripted-session-args sandbox with model" (equal (scripted-session-args "stub/stub-1" "sandbox") '("--permissions" "sandbox" "--model" "stub/stub-1")))
(check "scripted-session-args explicit auto with model" (equal (scripted-session-args "stub/stub-1" "auto") '("--permissions" "auto" "--model" "stub/stub-1")))
(check "scripted-session-args nil permissions defaults to auto" (equal (scripted-session-args nil nil) '("--permissions" "auto")))
(check "extract-script-answer strips echoed prompt line"
       (equal (extract-script-answer (format nil "~C -- check~%Hello from Autolith~%" (code-char #x203a))) "Hello from Autolith"))
(check "extract-script-answer keeps tool-marker and answer"
       (equal (extract-script-answer (format nil "~C hi~%* self.redefine~%Done.~%" (code-char #x203a))) (format nil "* self.redefine~%Done.")))
(check "extract-script-answer returns nil on empty" (null (extract-script-answer "   ")))
(check "extract-script-answer returns nil on prompt echo only"
       (null (extract-script-answer (format nil "~C hi~%" (code-char #x203a)))))
(check "extract-script-answer handles v0.85.0 prompt echo and bullet tool line"
       (equal (extract-script-answer (format nil "~C fix it~%~C self.redefine~%Done.~%"
                                             (code-char #x203a) (code-char #x25cf)))
              (format nil "~C self.redefine~%Done." (code-char #x25cf))))
(check "extract-script-answer keeps v0.85.0 multi-tool transcript and answer"
       (equal (extract-script-answer
               (format nil "~C task~%~C bash~%output 1~%output 2~%~C self.commit~%committed~%Final answer line 1~%line 2~%"
                       (code-char #x203a) (code-char #x25cf) (code-char #x25cf)))
              (format nil "~C bash~%output 1~%output 2~%~C self.commit~%committed~%Final answer line 1~%line 2"
                      (code-char #x25cf) (code-char #x25cf))))
(check "extract-script-answer handles CRLF v0.85.0 output"
       (equal (extract-script-answer (format nil "~C hello~C~C~C bash~C~CAnswer~C~C"
                                             (code-char #x203a) #\Return #\Newline
                                             (code-char #x25cf) #\Return #\Newline #\Return #\Newline))
              (format nil "~C bash~C~CAnswer" (code-char #x25cf) #\Return #\Newline)))

;; permissions defaults and the 0.68.0+ / < 0.68.0 job dispatch
(check "job-permissions defaults to sandbox" (equal (job-permissions nil) "sandbox"))
(check "job-permissions keeps explicit sandbox" (equal (job-permissions "sandbox") "sandbox"))
(check "job-permissions keeps explicit auto" (equal (job-permissions "auto") "auto"))
(check "job-permissions falls back to sandbox on unknown" (equal (job-permissions "full") "sandbox"))
(let ((real-legacy (fdefinition 'run-autolith-job-legacy))
      (real-scripted (fdefinition 'run-autolith-job-scripted))
      (called nil))
  (unwind-protect
       (progn
         (setf (fdefinition 'run-autolith-job-legacy) (lambda (&rest args) (declare (ignore args)) (setf called :legacy) "legacy"))
         (setf (fdefinition 'run-autolith-job-scripted) (lambda (&rest args) (declare (ignore args)) (setf called :scripted) "scripted"))
         (setf *autolith-job-mode* :run-job)
         (check "run-autolith-job dispatches < 0.68.0 to run-job"
                (and (equal (run-autolith-job nil "p" nil 10 "sandbox") "legacy") (eq called :legacy)))
         (setf *autolith-job-mode* :scripted)
         (check "run-autolith-job dispatches >= 0.68.0 to scripted"
                (and (equal (run-autolith-job nil "p" nil 10 "sandbox") "scripted") (eq called :scripted))))
    (setf (fdefinition 'run-autolith-job-legacy) real-legacy
          (fdefinition 'run-autolith-job-scripted) real-scripted
          (symbol-value '*autolith-job-mode*) nil)))

;; scripted job runner on v0.85.0 stdout: sandbox by default, bridge-side timeout, ignored role note
(let ((real-exec (fdefinition 'pig:ctx-exec))
      (real-widget (fdefinition 'pig:ctx-set-widget))
      (real-status (fdefinition 'pig:ctx-set-status))
      (real-cancelled (fdefinition 'pig:ctx-cancelled-p))
      (seen-args nil) (seen-timeout nil) (seen-prompt nil) (killed nil))
  (unwind-protect
       (progn
         (setf *autolith-job-mode* :scripted)
         (setf (fdefinition 'pig:ctx-set-widget) (lambda (&rest args) (declare (ignore args)) nil))
         (setf (fdefinition 'pig:ctx-set-status) (lambda (&rest args) (declare (ignore args)) nil))
         (setf (fdefinition 'pig:ctx-cancelled-p) (lambda (&rest args) (declare (ignore args)) nil))
         (setf (fdefinition 'pig:ctx-exec)
               (lambda (ctx cmd &key args timeout &allow-other-keys)
                 (declare (ignore ctx))
                 (cond ((equal cmd "mktemp")
                        (let ((dir (string-right-trim '(#\Newline #\Return)
                                                      (with-output-to-string (out)
                                                        (sb-ext:run-program "mktemp" '("-d" "-t" "autolith-bridge-test.XXXXXX")
                                                                            :search t :output out :error nil)))))
                          (pig::make-exec-result (format nil "~A~%" dir) "" 0 nil nil)))
                       ((equal cmd "bash")
                        (setf seen-args args seen-timeout timeout
                              seen-prompt (slurp (fourth args)))
                        (if killed
                            (pig::make-exec-result "" "" 143 t nil)
                            (pig::make-exec-result
                             (format nil "~C do it~%~C bash~%ran~%Answer line~%"
                                     (code-char #x203a) (code-char #x25cf))
                             "" 0 nil nil)))
                       (t (pig::make-exec-result "" "" 0 nil nil)))))
         (let ((res (run-autolith-job nil "do it" "reviewer" 7 "sandbox")))
           (check "scripted job succeeds with v0.85.0 output"
                  (and (not (gethash "is_error" res))
                       (search "Answer line" (gethash "content" res))
                       (search (string (code-char #x25cf)) (gethash "content" res))))
           (check "scripted job passes sandbox permissions and no run-job"
                  (and (equal (subseq seen-args (- (length seen-args) 2)) '("--permissions" "sandbox"))
                       (not (member "run-job" seen-args :test #'equal))))
           (check "scripted job writes the prompt to the stdin file" (equal seen-prompt (format nil "do it~%")))
           (check "scripted job enforces the bridge-side timeout in ms" (= seen-timeout 7000))
           (check "scripted job notes an ignored role in output and metadata"
                  (let ((details (gethash "details" res)))
                    (and (equal (gethash "mode" details) "scripted")
                         (search "role \"reviewer\" was ignored" (gethash "content" res))
                         (search "reviewer" (gethash "note" details))))))
         (setf killed t)
         (let ((res (run-autolith-job nil "slow job" nil 5 nil)))
           (check "scripted job killed at the bridge timeout reports timed-out"
                  (and (eq (gethash "is_error" res) t)
                       (search "did not finish within 5 seconds" (gethash "content" res))))
           (check "scripted job defaults permissions to sandbox when omitted"
                  (and (member "--permissions" seen-args :test #'equal)
                       (member "sandbox" seen-args :test #'equal)))))
    (setf (fdefinition 'pig:ctx-exec) real-exec
          (fdefinition 'pig:ctx-set-widget) real-widget
          (fdefinition 'pig:ctx-set-status) real-status
          (fdefinition 'pig:ctx-cancelled-p) real-cancelled
          (symbol-value '*autolith-job-mode*) nil)))

;; P1: watcher thread catches host-call-cancelled and arbitrary errors from show/update without dying
(let ((real-widget (fdefinition 'pig:ctx-set-widget))
      (real-status (fdefinition 'pig:ctx-set-status))
      (show-attempts 0))
  (unwind-protect
       (progn
         (setf (fdefinition 'pig:ctx-set-widget)
               (lambda (&rest args)
                 (declare (ignore args))
                 (incf show-attempts)
                 (error 'pig:host-call-cancelled :message "request cancelled")))
         (setf (fdefinition 'pig:ctx-set-status)
               (lambda (&rest args)
                 (declare (ignore args))
                 (error "stale session")))
         (let* ((run (make-run :id "cancel-test"))
                (stop (list nil))
                (polls 0)
                (thread (spawn-watch nil run stop (lambda () (incf polls)))))
           (sleep 0.35)
           (setf (car stop) t)
           (let ((res (sb-thread:join-thread thread :default :crashed)))
             (check "watcher thread exits cleanly when show signals host-call-cancelled"
                    (and (not (eq res :crashed)) (plusp show-attempts) (>= polls 2))))))
    (setf (fdefinition 'pig:ctx-set-widget) real-widget
          (fdefinition 'pig:ctx-set-status) real-status)))

;; P2: incremental-file-poller tracks byte offset, handles truncation, and preserves forms before malformed lines
(let ((path (format nil "/tmp/autolith-bridge-inc-test-~D.sexp" (get-internal-real-time))))
  (unwind-protect
       (let* ((seen '())
              (errs 0)
              (poll (incremental-file-poller path
                                             (lambda (form) (push form seen))
                                             (lambda (e) (declare (ignore e)) (incf errs)))))
         ;; 1. Missing file is a clean no-op
         (funcall poll)
         (check "incremental: missing file yields no forms" (null seen))
         ;; 2. Append one complete form + an incomplete trailing form
         (with-open-file (out path :direction :output :if-exists :supersede :external-format :utf-8)
           (write-string (format nil "(:ev 1)~%(:ev 2 ") out))
         (funcall poll)
         (check "incremental: reads complete form and holds partial"
                (and (equal (reverse seen) '((:ev 1))) (zerop errs)))
         ;; 3. Finish the partial form + append a malformed line + another valid form
         (with-open-file (out path :direction :output :if-exists :append :external-format :utf-8)
           (write-string (format nil ":ok)~%)bad-line~%(:ev 3)~%") out))
         (funcall poll)
         (check "incremental: completes partial, keeps forms around malformed line, records error"
                (and (equal (reverse seen) '((:ev 1) (:ev 2 :ok) (:ev 3)))
                     (= errs 1)))
         ;; 4. Malformed trailing line without newline keeps preceding form and stops without dropping future lines
         (with-open-file (out path :direction :output :if-exists :append :external-format :utf-8)
           (write-string (format nil "(:ev 4)~%)trailing-bad") out))
         (funcall poll)
         (check "incremental: keeps form before malformed trailing line without newline"
                (equal (reverse seen) '((:ev 1) (:ev 2 :ok) (:ev 3) (:ev 4))))
         ;; Once newline and next valid record arrive, it recovers cleanly
         (with-open-file (out path :direction :output :if-exists :append :external-format :utf-8)
           (write-string (format nil "~%(:ev 5)~%") out))
         (funcall poll)
         (check "incremental: recovers after malformed trailing line gets newline"
                (equal (reverse seen) '((:ev 1) (:ev 2 :ok) (:ev 3) (:ev 4) (:ev 5))))
         ;; 5. Truncation/shrink resets byte offset to 0
         (with-open-file (out path :direction :output :if-exists :supersede :external-format :utf-8)
           (write-string (format nil "(:ev 99)~%") out))
         (funcall poll)
         (check "incremental: truncation resets offset to 0"
                (equal (first seen) '(:ev 99))))
    (ignore-errors (delete-file path))))

;; P2: legacy session path passes explicit timeouts to ctx-exec and handles fast-finishing turns without timing out
(let ((real-exec (fdefinition 'pig:ctx-exec))
      (real-widget (fdefinition 'pig:ctx-set-widget))
      (real-status (fdefinition 'pig:ctx-set-status))
      (real-conv (fdefinition 'conversation-text))
      (real-stop (fdefinition 'stop-session))
      (timeouts '()))
  (unwind-protect
       (progn
         (setf (fdefinition 'pig:ctx-set-widget) (lambda (&rest args) (declare (ignore args)) nil))
         (setf (fdefinition 'pig:ctx-set-status) (lambda (&rest args) (declare (ignore args)) nil))
         (setf (fdefinition 'stop-session) (lambda (id) (declare (ignore id)) nil))
         (setf (fdefinition 'conversation-text)
               (lambda (id)
                 (declare (ignore id))
                 (format nil "(:PROVIDER-ITEM :SEQ 1 :WIRE-JSON \"{\\\"role\\\":\\\"assistant\\\",\\\"content\\\":[{\\\"type\\\":\\\"output_text\\\",\\\"text\\\":\\\"fast answer\\\"}]}\")~%")))
         (setf (fdefinition 'pig:ctx-exec)
               (lambda (ctx cmd &key args timeout &allow-other-keys)
                 (declare (ignore ctx cmd))
                 (push timeout timeouts)
                 (cond ((member "--detached" args :test #'equal)
                        (pig::make-exec-result (format nil "Conversation 3-FAST1  PID 999~%") "" 0 nil nil))
                       ((member "tell" args :test #'equal)
                        (pig::make-exec-result "" "" 0 nil nil))
                       ((member "status" args :test #'equal)
                        ;; Already idle before first poll (fast turn)
                        (pig::make-exec-result "(:SESSION :SESSION-ID \"3FAST1\" :STATE :IDLE)" "" 0 nil nil))
                       (t (pig::make-exec-result "" "" 0 nil nil)))))
         (let ((res (run-autolith-session-legacy nil "quick question" nil 5)))
           (check "legacy fast turn succeeds instead of timing out"
                  (and (not (gethash "is_error" res))
                       (search "fast answer" (gethash "content" res))))
           (check "legacy exec calls all pass explicit positive timeouts"
                  (and (>= (length timeouts) 3)
                       (every (lambda (ms) (and (integerp ms) (plusp ms))) timeouts)))))
    (setf (fdefinition 'pig:ctx-exec) real-exec
          (fdefinition 'pig:ctx-set-widget) real-widget
          (fdefinition 'pig:ctx-set-status) real-status
          (fdefinition 'conversation-text) real-conv
          (fdefinition 'stop-session) real-stop)))

(format t "~:[all checks passed~;~:*~D check(s) failed~]~%" (and (plusp *failures*) *failures*))
(sb-ext:exit :code (if (zerop *failures*) 0 1))
