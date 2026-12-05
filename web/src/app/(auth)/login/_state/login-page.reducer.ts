import { mergePatch, setSlice } from "@/lib/reducers/slice";

export type LoginForm = {
  username: string;
  password: string;
  // Set when the account must choose a new password before it can sign in.
  newPassword: string;
  confirmPassword: string;
  agreed: boolean;
};

export type LoginTerms = {
  open: boolean;
  readToEnd: boolean;
};

export type LoginStatus = {
  checking: boolean;
  submitting: boolean;
  error: string;
  mustChange: boolean;
  // The change form was reached from a stored session (page reload), so the
  // current password has not been typed on this page yet.
  askCurrent: boolean;
};

export type LoginPageState = {
  form: LoginForm;
  terms: LoginTerms;
  status: LoginStatus;
};

export type LoginPageAction =
  | { type: "formChanged"; patch: Partial<LoginForm> }
  | { type: "termsChanged"; patch: Partial<LoginTerms> }
  | { type: "termsAgreed" }
  | { type: "statusCheckFailed"; error: string }
  | { type: "statusChecked" }
  | { type: "validationFailed"; error: string }
  | { type: "submitStarted" }
  | { type: "submitFailed"; error: string }
  | { type: "submitFinished" }
  | { type: "mustChangePassword"; username?: string; askCurrent?: boolean };

export const initialLoginPageState: LoginPageState = {
  form: { username: "ARTEX", password: "", newPassword: "", confirmPassword: "", agreed: false },
  terms: { open: false, readToEnd: false },
  status: { checking: true, submitting: false, error: "", mustChange: false, askCurrent: false },
};

function withStatus(state: LoginPageState, patch: Partial<LoginStatus>): LoginPageState {
  return setSlice(state, "status", mergePatch(state.status, patch));
}

export function loginPageReducer(state: LoginPageState, action: LoginPageAction): LoginPageState {
  switch (action.type) {
    case "formChanged":
      return setSlice(state, "form", mergePatch(state.form, action.patch));
    case "termsChanged":
      return setSlice(state, "terms", mergePatch(state.terms, action.patch));
    case "termsAgreed":
      return { ...state, form: { ...state.form, agreed: true }, status: { ...state.status, error: "" } };
    case "statusCheckFailed":
    case "validationFailed":
    case "submitFailed":
      return withStatus(state, { error: action.error });
    case "statusChecked":
      return withStatus(state, { checking: false });
    case "submitStarted":
      return withStatus(state, { submitting: true, error: "" });
    case "submitFinished":
      return withStatus(state, { submitting: false });
    case "mustChangePassword": {
      const next = withStatus(state, {
        mustChange: true,
        askCurrent: action.askCurrent ?? false,
        checking: false,
        error: "",
      });
      return action.username ? setSlice(next, "form", mergePatch(next.form, { username: action.username })) : next;
    }
  }
}
